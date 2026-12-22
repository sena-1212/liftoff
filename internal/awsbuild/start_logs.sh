# pre_build: 로그를 켠 빌드는 서버에서 로그 처리기(cmd/liftoff-buildlog)를 받아 SHA-256을 확인해 둔다. 받는 시간은 빌드
# 사용량에 넣지 않는다(buildTiming). 받지 못하거나 다르면 처리기 없이 빌드하고, 빌드 스크립트는 가리기 전 출력을 남기지 않는다.
# 일시적 오류는 curl이 다시 시도하고, 기다림은 모두 합쳐 약 1분으로 묶는다. 이 단계가 실패하면 CodeBuild가 build 단계를
# 건너뛰므로 실패로 끝나지 않는다. 로그 폴더는 post_build(finish_logs.sh)가 지운다.
(
    set +e
    url="${LIFTOFF_LOG_URL:-}" token="${LIFTOFF_LOG_TOKEN:-}" sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
    [[ -n "$url" && -n "$token" && -n "$sha" ]] || exit 0
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0
    umask 077
    printf '%s' "$url" > "$dir/url" && printf '%s' "$token" > "$dir/token" &&
        printf 'Authorization: Bearer %s\n' "$token" > "$dir/header" && : > "$dir/secrets" &&
        { [[ -z "${LIFTOFF_REGISTRY_HOST:-}" ]] || printf 'registry\0%s\0' "$LIFTOFF_REGISTRY_HOST" >> "$dir/secrets"; } &&
        curl --fail --silent --connect-timeout 5 --max-time 15 --retry 3 --retry-max-time 45 \
            -H @"$dir/header" -o "$dir/helper.new" "$url/helper" > /dev/null 2>&1 &&
        sum=$(sha256sum "$dir/helper.new") && [[ "${sum%% *}" == "$sha" ]] &&
        chmod 700 "$dir/helper.new" && mv -- "$dir/helper.new" "$dir/helper"
    rm -f -- "$dir/helper.new"
) || true
