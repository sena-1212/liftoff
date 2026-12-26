# 저장소의 언어를 감지한다. 실패해도 결과를 꺼내도록 종료 코드와 출력을 파일로 남긴다.
ARG RAILPACK_IMAGE
FROM ${RAILPACK_IMAGE} AS detect
COPY --from=liftoff args /liftoff/args
COPY . /app
# php-unavailable: PHP 이미지 목록에 닿지 못했다. jdks: 고를 수 있는 JDK. jdk: 저장소의 버전 파일에 적은 JDK.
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
