# syntax=docker/dockerfile:1
#
# Liftoff 이미지 두 개를 한 파일에서 만든다.
#   docker buildx build --target server -t liftoff-server .
#   docker buildx build --target agent  -t liftoff-agent  .
#   docker buildx build --target buildlog -t liftoff-buildlog .
# 두 타깃이 의존성 단계(deps)를 함께 써서 go mod download 레이어를 공유한다.
# 베이스 이미지는 태그와 다이제스트로 고정하고, Dependabot(docker)이 갱신한다.

# ---- 빌드 공통 ----
# 빌드는 빌더의 기본 플랫폼에서 돌리고 GOOS/GOARCH로 대상 플랫폼용으로 교차 컴파일한다(에뮬레이션 없음).
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS deps
WORKDIR /src
# 의존성 목록만 먼저 복사해, 소스가 바뀌어도 모듈 다운로드 레이어는 캐시에서 쓴다.
# 모듈은 캐시 마운트가 아니라 레이어에 받는다. CI의 type=gha 캐시는 레이어만 보존하고 캐시 마운트 내용은 보존하지 않으므로,
# 새 러너에서도 이 레이어를 재사용해 모듈을 다시 받지 않는다.
COPY go.mod go.sum ./
RUN go mod download -x

FROM deps AS source
COPY cmd ./cmd
COPY internal ./internal

# 바이너리마다 단계를 나눈다. --target server는 에이전트를 컴파일하지 않고, 두 타깃을 함께 빌드하면 병렬로 돈다.
# 컴파일 결과는 캐시 마운트(go-build)에 남아 한쪽 코드만 바뀌어도 나머지 패키지는 다시 컴파일하지 않는다(같은 빌더 안에서).
FROM source AS build-server
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/liftoff-server ./cmd/liftoff-server

# 외부 빌더(CodeBuild) 안에서 빌드 스크립트가 받아 쓰는 빌드 로그 처리기다. buildlog 타깃 이미지로 게시하고, 서버 이미지에는
# 그 SHA-256만 넣는다(서버가 이 값을 태그로 가리킨다). 두 타깃이 따로 빌드해도 같은 바이트가 나오도록 재현 가능하게 만든다
# (고정한 Go 이미지, -trimpath, VCS 정보 없음). CodeBuild 이미지(amazonlinux-x86_64-standard)에 맞춰 linux/amd64로 만든다.
FROM source AS build-buildlog
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/liftoff-buildlog ./cmd/liftoff-buildlog && \
    sum=$(sha256sum /out/liftoff-buildlog) && \
    echo "${sum%% *}" > /out/liftoff-buildlog.sha256

FROM source AS build-agent
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/liftoff-agent ./cmd/liftoff-agent

# ---- server ----
# 정적 바이너리라 libc가 필요 없다. distroless static은 CA 인증서·tzdata·nonroot 사용자(65532)만 담는다.
# 셸이 없어 HEALTHCHECK를 두지 않는다. 상태 점검은 오케스트레이터(로드 밸런서·kamal-proxy 등)가 HTTP로 한다.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS server
COPY --from=build-server /out/liftoff-server /usr/local/bin/liftoff-server
COPY --from=build-buildlog /out/liftoff-buildlog.sha256 /usr/local/lib/liftoff/liftoff-buildlog.sha256
USER 65532:65532
# 서버의 기본 주소는 127.0.0.1:8080이라 컨테이너 밖에서 닿지 않는다. 실행할 때 LIFTOFF_LISTEN_ADDR=:8080을 준다.
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/liftoff-server"]

# ---- buildlog ----
# 빌드 로그 처리기 이미지다. 빌더는 실행하지 않고 바이너리만 꺼낸다(docker create·cp). 태그는 바이너리의 SHA-256이다.
FROM scratch AS buildlog
COPY --from=build-buildlog /out/liftoff-buildlog /liftoff-buildlog
ENTRYPOINT ["/liftoff-buildlog"]

# ---- agent ----
# 에이전트는 git과 docker CLI를 실행한다. docker:cli(alpine)는 둘과 ca-certificates를 이미 담고 있다.
# Docker 소켓 접근은 root와 같은 권한이므로 Portainer agent, Dokploy처럼 root로 실행한다.
# 비root로 돌리려면 docker run --user <uid> --group-add <소켓 GID>로 소켓 그룹을 준다.
FROM docker:29.10.2-cli@sha256:7033d6e9290fd5ef08d3844decb87257ec87670a62865d5be57f8fa10bbb3a08 AS agent
# 에이전트가 쓰지 않는 compose 플러그인은 지운다(취약점 검사 대상과 공격 면을 줄인다). docker build에 쓰는 buildx는 남긴다.
RUN rm /usr/local/libexec/docker/cli-plugins/docker-compose
# 베이스 이미지보다 Alpine 보안 수정이 먼저 나오는 경우가 있어 설치된 패키지를 올린다(예: busybox CVE-2026-124747).
RUN apk upgrade --no-cache
COPY --from=build-agent /out/liftoff-agent /usr/local/bin/liftoff-agent
# 베이스 이미지의 docker-entrypoint.sh와 CMD ["sh"]를 바꾼다.
ENTRYPOINT ["/usr/local/bin/liftoff-agent"]
CMD []
