# get_log_token <주소>: 이 시도의 로그 토큰을 표준 출력에 쓴다. 순간 오류는 30초 안에서 다시 시도한다.
# 서버가 이 경로를 모르거나 신원을 인정하지 않으면 다시 묻지 않는다.
get_log_token() {
    local proof delay remaining deadline=$((SECONDS + 30))
    for delay in 2 ""; do
        proof=$(prove_to "$1")
        [[ -z "$proof" && -n "$delay" ]] || break
        sleep "$delay"
    done
    for delay in 1 2 4 8 8 ""; do
        remaining=$((deadline - SECONDS))
        (( remaining > 0 )) || return
        request_token "$1" "$proof" "$remaining"
        case "$answer_status" in
        200) printf '%s' "$answer_token"; return ;;
        000 | 429 | 5??) ;;
        *) return ;;
        esac
        [[ -n "$delay" ]] && (( SECONDS + delay < deadline )) || return
        sleep "$delay"
    done
}

# pre_build: 처리기를 받아 해시를 확인하고 전송 프로세스(serve)를 띄운다(받기는 모두 합쳐 60초).
# 이 단계가 실패하면 빌드 서비스가 build 단계를 건너뛰므로, 무엇이 실패해도 처리기 없이 빌드한다.
# 받지 못한 까닭은 로그 폴더의 failure에 남겨 build.sh가 내보낸다.
(
    set +e
    url="${LIFTOFF_LOG_URL:-}" image="${LIFTOFF_LOG_HELPER_IMAGE:-}" sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
    [[ -n "$url" && -n "$image" && -n "$sha" ]] || exit 0
    umask 077
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0

    # timeout이 docker pull 등 프로세스 그룹 전체를 끝내게, 셸 함수의 정의를 새 bash에 넘긴다.
    # 로그인 정보를 포함한 임시 파일은 fetch 폴더에만 생긴다.
    mkdir "$dir/fetch" || exit 0
    timeout --kill-after=5s 60s bash -c "$(declare -f)"$'\n''fetch_helper "$@"' fetch_helper "$image" "$dir/fetch/helper"
    status=$? failure=""
    if [[ "$status" == 124 || "$status" == 137 ]]; then
        failure=fetch_timeout
    elif [[ "$status" != 0 ]]; then
        failure=fetch_failed
    elif ! sum=$(sha256sum "$dir/fetch/helper") || [[ "${sum%% *}" != "$sha" ]]; then
        failure=hash_mismatch
    elif ! { chmod 700 "$dir/fetch/helper" && mv -- "$dir/fetch/helper" "$dir/helper"; }; then
        failure=prepare_failed
    fi
    rm -rf -- "$dir/fetch"
    [[ -z "$failure" ]] || { printf '%s\n' "$failure" > "$dir/failure"; exit 0; }

    # 토큰을 받지 못하면 로그를 보내지 않고 빌드한다.
    token=$(get_log_token "$url/log-token")
    [[ -n "$token" ]] || : > "$dir/token-missing"

    # 토큰은 프로세스 목록에 보이지 않게 표준 입력으로 넘긴다. 준비되지 않으면 소켓을 지워 쓰지 않게 한다.
    # 전송 프로세스가 이 단계의 출력을 쥐면 빌드 서비스가 단계 끝을 기다린다.
    registry=${LIFTOFF_REGISTRY_HOST:-}
    account=$(registry_account "$registry")
    exec {ready}< <(exec "$dir/helper" serve --socket "$dir/s" --url "$url" --registry "$registry" --registry-account "$account" \
        2>/dev/null <<< "$token")
    read -r -t 5 -u "$ready" line
    exec {ready}<&-
    [[ "$line" == ready ]] || rm -f -- "$dir/s"
) || true
