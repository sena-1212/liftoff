# syntax=docker/dockerfile:1
# Liftoff가 저장소 루트의 이 Dockerfile로 빌드한다. 빌드 인자는 Liftoff가 넘긴다.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/cloudverify .

# 빌드 단계 probe. 같은 VM의 다른 앱도 같은 빌드 캐시를 쓰므로 배포 ID를 이 RUN의 입력으로 넣어
# 배포마다 다시 돌게 한다(다른 배포가 남긴 결과를 재사용하지 않는다). 연결 결과와 상관없이 빌드는 성공한다.
COPY probe.json /src/probe.json
ARG LIFTOFF_DEPLOYMENT_ID=unknown
RUN LIFTOFF_DEPLOYMENT_ID="$LIFTOFF_DEPLOYMENT_ID" /out/cloudverify buildprobe /src/probe.json /out/build-probe.json

FROM scratch
ARG LIFTOFF_COMMIT_SHA=unknown
ARG LIFTOFF_DEPLOYMENT_ID=unknown
ENV LIFTOFF_COMMIT_SHA=$LIFTOFF_COMMIT_SHA \
    LIFTOFF_DEPLOYMENT_ID=$LIFTOFF_DEPLOYMENT_ID
COPY --from=build --chmod=0755 /out/cloudverify /cloudverify
COPY --from=build --chmod=0644 /out/build-probe.json /build-probe.json
COPY --chmod=0644 app.json probe.json /
USER 65532:65532
ENTRYPOINT ["/cloudverify"]
