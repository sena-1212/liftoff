# 저장소의 언어를 감지한다. 실패해도 결과를 꺼내도록 종료 코드와 출력을 파일로 남긴다.
ARG RAILPACK_IMAGE
FROM ${RAILPACK_IMAGE} AS detect
COPY --from=liftoff args /liftoff/args
COPY . /app
# 버전 서버가 답하지 않으면 railpack이 5분 넘게 기다리므로 시도 하나를 2분으로 끊는다.
# Java면 고를 수 있는 JDK와 저장소의 버전 파일에 적은 JDK를 railpack이 받은 mise에 묻는다.
# railpack은 PHP 이미지 목록을 받지 못한 것과 없는 버전을 구별하지 않으므로, 목록에 닿는지 따로 본다.
RUN mkdir /liftoff/out && cd /liftoff/out && \
    xargs -0 -s 2000000 sh -c 'timeout -s KILL 120 /railpack prepare /app --plan-out plan.json --info-out info.json --error-missing-start "$@" >output 2>&1; echo $? >code' railpack </liftoff/args; \
    if grep -qi "no version available for php" output; then \
        wget -q -T 10 -O /dev/null "https://registry.hub.docker.com/v2/repositories/dunglas/frankenphp/tags/?page_size=1" || echo >php-unavailable; \
    fi; \
    if grep -q '"providers": *"[^"]*java' info.json; then \
        export HOME=/tmp/railpack/mise MISE_CACHE_DIR=/tmp/railpack/mise/cache MISE_DATA_DIR=/tmp/railpack/mise/data MISE_SAFE=1; \
        mise=$(ls -d /tmp/railpack/mise/mise-* | head -n 1); \
        timeout 60 "$mise" --cd / ls-remote java >jdks; \
        MISE_TRUSTED_CONFIG_PATHS=/app MISE_IDIOMATIC_VERSION_FILE_ENABLE_TOOLS=java timeout 60 "$mise" --cd /app current java >jdk; \
    fi; \
    test -s code
FROM scratch
COPY --from=detect /liftoff/out/ /
