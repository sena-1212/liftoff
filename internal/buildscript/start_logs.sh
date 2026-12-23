# get_log_token <주소>: 이 시도의 로그 토큰을 표준 출력에 쓴다. 서버가 재시작하는 동안에도 받도록 120초 안에서 다시 시도한다.
# 서버가 이 경로를 모르거나 신원을 인정하지 않으면 다시 묻지 않는다.
get_log_token() {
    local proof delay remaining deadline=$((SECONDS + 120))
    for delay in 2 ""; do
        proof=$(prove_to "$1")
        [[ -z "$proof" && -n "$delay" ]] || break
        sleep "$delay"
    done
    for delay in 1 2 4 8 8 8 8 8 8 8 8 8 8 8 8 8 ""; do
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

# 로그 전송 프로세스(serve)를 띄운다. prepare.sh의 서브셸에서 돌고, dir은 처리기가 든 폴더다.
# 공개 주소가 없으면 로그를 보내지 않는다. logs는 로그를 켠 빌드라는 표시다.
url="${LIFTOFF_LOG_URL:-}"
[[ -n "$url" ]] || exit 0
: > "$dir/logs"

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
