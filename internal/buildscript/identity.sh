# 서버에 이 빌드의 신원을 증명하고 토큰을 받는 함수다. start_logs.sh와 build.sh 앞에 붙는다.

# 이 주소의 서버에 보낼 신원 증명을 표준 출력에 쓴다.
prove_to() {
    local host="${1#*://}"
    prove_build "${host%%/*}"
}

# request_token <주소> <증명> <제한 시간(초)>: answer_status(연결하지 못했으면 000), answer_code, answer_body(200의 본문),
# answer_token, answer_retry_after를 정한다. 증명은 프로세스 목록에 보이지 않게 표준 입력으로 넘기고, 응답은 파일에 쓰지 않는다.
# 증명을 만들지 못했으면 서버가 거절하고 로그에 남기도록 증명이 아닌 값을 보낸다.
request_token() {
    local response
    answer_status=000 answer_code="" answer_body="" answer_token="" answer_retry_after=0
    response=$(printf 'header = "Authorization: Bearer %s"\n' "${2:-unproven}" |
        curl --silent --config - --request POST --max-time "$3" --write-out '\n%{http_code} %header{retry-after}' \
            -- "$1" 2>/dev/null) || return 0
    if [[ "${response##*$'\n'}" =~ ^([0-9]{3})\ ([0-9]{0,4}) ]]; then
        answer_status=${BASH_REMATCH[1]} answer_retry_after=$((10#0${BASH_REMATCH[2]}))
    fi
    response="${response%$'\n'*}"
    if [[ "$answer_status" == 200 ]]; then
        answer_body=$response
        answer_token=$(printf '%s' "$response" | jq -r '.token | strings' 2>/dev/null) || answer_token=""
    else
        answer_code=$(printf '%s' "$response" | jq -r '.error.code | strings' 2>/dev/null) || answer_code=""
    fi
}

