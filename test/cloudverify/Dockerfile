# syntax=docker/dockerfile:1
# Liftoff가 저장소 루트의 이 Dockerfile로 빌드한다. 빌드 인자는 Liftoff가 넘긴다.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/cloudverify .

# 빌드 단계 probe. probe.json을 이 줄 바로 앞에서 복사하므로 probe.json이 바뀔 때만 이 RUN이 캐시 없이 다시 돈다
# (앞 단계의 main.go·go.mod가 바뀌어도 다시 돈다). 연결 결과와 상관없이 빌드는 성공한다.
COPY probe.json /src/probe.json
RUN /out/cloudverify buildprobe /src/probe.json /out/build-probe.json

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
