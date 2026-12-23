# 클라우드별 어댑터(buildscript.StartLogs)가 정한 fetch_helper·registry_account와 identity.sh의 함수를 쓴다.

# get_log_token <주소>: 신원을 증명해 이 시도의 로그 토큰을 받아 표준 출력에 쓴다. 받지 못하면 아무것도 쓰지 않는다. 증명 만들기와
# 요청의 순간 오류(서버 재시작 등)는 30초 안에서 간격을 늘려 가며 다시 시도한다. 이 경로를 모르는 서버(이전 버전으로 되돌린
# 서버)나 신원을 인정하지 않는 서버에는 다시 묻지 않는다.
get_log_token() {
    local proof delay remaining deadline=$((SECONDS + 30))
    for delay in 2 5 ""; do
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

# pre_build: 로그를 켠 빌드는 처리기 이미지를 받아 처리기(cmd/liftoff-buildlog)를 꺼내고 내용 해시를 확인한 뒤, 빌드마다
# 하나 뜨는 전송 프로세스(serve)를 띄운다. 이 단계는 빌드 사용량 구간 밖이다(buildTiming). 무엇이 실패해도 처리기 없이
# 빌드하고, 빌드 스크립트는 가리기 전 출력을 남기지 않는다. 이 단계가 실패하면 빌드 서비스가 build 단계를 건너뛰므로 실패로
# 끝나지 않는다. 로그 폴더는 post_build(finish_logs.sh)가 지운다.
# 처리기 받기는 모두 합쳐 60초 안이다(넘으면 TERM, 5초 뒤 KILL). 받지 못한 까닭은 로그 폴더의 failure에 남겨 build 단계가
# 내보낸다(build.sh의 LIFTOFF_LOG_HELPER_FAILURE).
(
    set +e
    url="${LIFTOFF_LOG_URL:-}" image="${LIFTOFF_LOG_HELPER_IMAGE:-}" sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
    [[ -n "$url" && -n "$image" && -n "$sha" ]] || exit 0
    umask 077
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0

    # timeout은 명령을 새 프로세스 그룹에서 돌려 시간이 지나면 그 안의 프로세스(docker pull 등)를 함께 끝낸다. 셸 함수는 바로
    # 실행하지 못하므로 함수 정의를 새 bash에 넘긴다. 받는 동안의 임시 파일(로그인 정보 포함)은 fetch 폴더에만 생긴다.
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

    # 토큰을 받지 못하면 로그를 보내지 않고 빌드한다. post_build가 token_missing을 내보낸다.
    token=$(get_log_token "$url/log-token")
    [[ -n "$token" ]] || : > "$dir/token-missing"

    # 토큰은 표준 입력으로 넘겨 프로세스 목록에 보이지 않게 한다. 전송 프로세스는 ready 전에 로그 폴더에 가릴 값 파일(토큰·
    # 레지스트리)과 상태 파일을 만든다. 토큰이 없으면 보내지 않는다. 준비되지 않으면 소켓을 지워
    # 빌드 스크립트가 쓰지 않게 한다(post_build가 serve_missing을 내보낸다). 전송 프로세스는 이
    # 단계의 출력을 쥐지 않는다(쥐면 빌드 서비스가 단계 끝을 기다린다).
    registry=${LIFTOFF_REGISTRY_HOST:-}
    account=$(registry_account "$registry")
    exec {ready}< <(exec "$dir/helper" serve --socket "$dir/s" --url "$url" --registry "$registry" --registry-account "$account" \
        2>/dev/null <<< "$token")
    read -r -t 5 -u "$ready" line
    exec {ready}<&-
    [[ "$line" == ready ]] || rm -f -- "$dir/s"
) || true
