set -e
set -o pipefail
export LC_ALL=C
unset LIFTOFF_FAILURE_CODE LIFTOFF_COMMIT LIFTOFF_FAILURE LIFTOFF_RESULT

# 로그 전송 주소와 토큰은 지역 변수로 옮기고 자식 환경에서 뺀다.
log_url="${LIFTOFF_LOG_URL:-}"
log_token="${LIFTOFF_LOG_TOKEN:-}"
# 로그 가지(sed·awk)의 가상 메모리 상한(KiB)이다. 빌더는 넘기지 않고, 시험이 작게 줄일 때만 쓴다.
log_memory_kb="${LIFTOFF_LOG_MEMORY_KB:-524288}"
unset LIFTOFF_LOG_URL LIFTOFF_LOG_TOKEN LIFTOFF_LOG_MEMORY_KB

work=$(mktemp -d)
# 로그 전송기를 post_build 명령에 넘겼으면 그쪽이 전송기를 멈추고 작업 폴더를 지운다.
trap '[[ -n "${logs_handed_off:-}" ]] || { [[ -z "${sender_pid:-}" ]] || kill "$sender_pid" 2>/dev/null; rm -rf -- "$work"; }' EXIT
# 가린 빌드 로그를 모으는 스풀이다. 줄마다 줄바꿈으로 끝나고, 배경 전송기가 바이트 위치로 읽어 보낸다.
: > "$work/log"

# main의 지역 배열에 가릴 값을 더한다. 서버의 deploy.Secrets와 같은 꼴(원문, URL 쿼리·경로 인코딩, base64 네 가지)이다.
# 자식 환경에는 내보내지 않는다. 다음 명령의 로그 가지부터 가린다. LC_ALL=C라 한 글자가 한 바이트다.
remember_secret() {
    local value="$1" query="" path="" c hex encoded i
    (( ${#value} >= 6 )) || return 0
    for (( i = 0; i < ${#value}; i++ )); do
        c="${value:i:1}"
        printf -v hex '%%%02X' "'$c"
        case "$c" in
            [A-Za-z0-9._~-]) query+="$c" path+="$c" ;;
            ' ') query+=+ path+=%20 ;;
            [\$\&+:=@]) query+="$hex" path+="$c" ;;
            *) query+="$hex" path+="$hex" ;;
        esac
    done
    secrets+=("$value" "$query" "${query//+/%20}" "$path")
    encoded=$(printf '%s' "$value" | base64 -w 0) || exit 1
    secrets+=("$encoded" "${encoded%%=*}")
    encoded="${encoded//+/-}"
    encoded="${encoded//\//_}"
    secrets+=("$encoded" "${encoded%%=*}")
}

# 로그인 값은 deploy.Secrets.AddBasic처럼 비밀번호와 "사용자:비밀번호"를 가린다.
remember_login() {
    local user="$1" password="$2"
    (( ${#password} >= 6 )) || return 0
    remember_secret "$password"
    remember_secret "$user:$password"
}

# 원문에서 겹치는 값도 끝까지 가린다.
redact_output() {
    local text="$1" value rest prefix start end=0 i
    local -a ends=()
    for value in "${secrets[@]}"; do
        rest="$text"
        while [[ "$rest" == *"$value"* ]]; do
            prefix="${rest%%"$value"*}"
            start=$(( ${#text} - ${#rest} + ${#prefix} ))
            if (( start + ${#value} > ${ends[start]:-0} )); then
                ends[start]=$(( start + ${#value} ))
            fi
            rest="${text:start+1}"
        done
    done
    for i in "${!ends[@]}"; do
        if (( i >= end )); then
            printf '%s[redacted]' "${text:end:i-end}"
        fi
        if (( ends[i] > end )); then end=${ends[i]}; fi
    done
    printf '%s' "${text:end}"
}

fail() {
    LIFTOFF_RESULT=failed
    export LIFTOFF_FAILURE_CODE="${2:-}"
    LIFTOFF_FAILURE=$(printf '%s' "$1" | base64 -w 0)
    export LIFTOFF_RESULT LIFTOFF_FAILURE
}

# 실패 이유에 남길 출력이다. 앞이 잘렸으면 ...를 붙인다.
# 이 명령이 스풀에 쓴 가린 줄의 끝을 쓰므로 끝부분의 경계에 걸친 값이나 앞이 잘린 개인 키가 남지 않는다. 로그 가지가
# 실패했으면 분류용 원문 끝부분(2001바이트까지 남겨 잘렸는지 안다)을 같은 규칙으로 가리고, 시작 표시가 잘려 나간 개인
# 키는 끝 표시 앞을 모두 가린다. 잘린 자리의 깨진 UTF-8은 서버가 지운다.
failure_output() {
    local text total
    if [[ "$log_ok" == 1 ]]; then
        total=$(( $(log_size) - log_start ))
        text=$(tail -c +"$((log_start + 1))" "$work/log" | tail -c 2000)
    else
        total=$(wc -c < "$work/output")
        text=$(tail -c 2000 "$work/output")
        text=$(redact_output "$text" | split_lines | sed -E -f "$work/filter.sed")
        local before="${text%%-----END*PRIVATE KEY-----*}"
        if [[ "$before" != "$text" && "$before" != *"-----BEGIN"*"PRIVATE KEY-----"* ]]; then
            text="[redacted]${text#*-----END*PRIVATE KEY-----}"
        fi
    fi
    text="${text#"${text%%[![:space:]]*}"}"
    text="${text%"${text##*[![:space:]]}"}"
    if [[ -z "$text" ]]; then
        printf '(no output)'
    elif (( total > 2000 )); then
        printf '...%s' "$text"
    else
        printf '%s' "$text"
    fi
}

log_size() {
    stat -c %s "$work/log" 2>/dev/null || echo 0
}

# 로그 가지의 sed 스크립트를 지금까지 알게 된 값으로 다시 쓴다. deploy.LogStream과 같은 차례로 가린다: ANSI 제어
# 문자를 지우고, 긴 값부터 가린 뒤 레지스트리 주소와 형식 규칙(deploy.Redact의 정규식을 POSIX ERE로 옮긴 것), 여러 줄에
# 걸친 개인 키를 가린다. 값은 ERE에서 글자 그대로 맞도록 이스케이프한다. 키 범위의 상태는 명령마다 처음부터다.
write_filter() (
    local value key_begin='-----BEGIN [^-]*PRIVATE KEY-----' key_end='-----END [^-]*PRIVATE KEY-----'
    umask 077
    {
        printf '%s\n' 's#\x1b\[[0-?]*[ -/]*[@-~]##g' 's#\x1b[]PX^_][^\x07\x1b]*(\x07|\x1b\\|$)##g' \
            's#\x1b[ -/]*[0-~]?##g'
        for value in "${secrets[@]}"; do
            [[ -n "$value" ]] && printf '%s %s\n' "${#value}" "$value"
        done | sort -rn | while read -r _ value; do
            printf 's#%s#[redacted]#g\n' "$(printf '%s' "$value" | sed -e 's/[]\/$*.^|?+(){}#[]/\\&/g')"
        done
        printf '%s\n' \
            's#\b[0-9]{12}\.dkr\.ecr[.-][a-z0-9.-]+\.amazonaws\.com(\.cn)?\b#[registry]#gI' \
            's#\b((AKIA|ASIA)[A-Z0-9]{16}|[0-9]{12}|gh[pousr]_[a-z0-9_]+|github_pat_[a-z0-9_]+|liftoff-[a-z0-9-]+-[0-9]+)\b|authorization[[:blank:]]*[:=][[:blank:]]*([a-z0-9._~-]+[[:blank:]]+)?[^[:space:]]+|(password|token|secret|access_key|LIFTOFF_[A-Z_]+)[[:blank:]]*[:=][[:blank:]]*(bearer[[:blank:]]+)?[^[:space:]]+|[a-z]+://[^/[:space:]]+@|\b(10|127)(\.[0-9]{1,3}){3}\b|\b(192\.168|172\.(1[6-9]|2[0-9]|3[01]))(\.[0-9]{1,3}){2}\b#[redacted]#gI' \
            "s#$key_begin.*$key_end#[redacted]#g" \
            "/$key_begin/,/$key_end/{" \
            "/$key_begin/{" "s#$key_begin.*#[redacted]#" b "}" \
            "/$key_end/{" "s#^.*$key_end#[redacted]#" b "}" \
            's#.*#[redacted]#' "}"
    } > "$work/filter.sed"
)

# split_lines는 \r도 줄 끝으로 다룬다(\r\n은 한 줄 끝). sed는 \n까지 기다리므로 \r로만 끝나는 진행 표시가 늦지 않게
# 앞에서 바꾼다. 한 글자 RS는 다음 바이트를 기다리지 않는다. RT는 gawk(CodeBuild 이미지의 awk)에만 있다.
split_lines() {
    awk 'BEGIN { RS = "[\r\n]" } { if (!(cr && RT == "\n" && $0 == "")) { print; fflush() } cr = (RT == "\r") }'
}

# 로그 가지: 가린 줄을 64KiB에서 나눠 스풀에 덧붙인다. 줄마다 바로 내보내야 하므로 sed -u와 awk fflush를 쓴다
# (stdbuf는 C stdio를 쓰는 도구에만 듣는다). 형식 규칙을 나누기 전에 적용해 나누는 자리에 걸친 값도 가린다. LC_ALL=C라
# awk의 길이는 바이트다. 세 도구는 한 줄을 통째로 들고 있으므로 줄바꿈 없는 출력이 끝없이 이어져도 메모리가 상한을
# 넘지 않게 가상 메모리를 제한한다. 넘거나 스풀에 쓰지 못하면 이 가지만 끝난다.
log_branch() (
    ulimit -v "$log_memory_kb" 2>/dev/null
    split_lines | sed -u -E -f "$work/filter.sed" |
        awk '{ while (length($0) > 65536) { print substr($0, 1, 65536); $0 = substr($0, 65537) } print; fflush() }' >> "$work/log"
)

# 빌드 원문은 작업 출력(CloudWatch)으로 보내지 않는다. 분류용 원문 끝부분과 가린 로그 가지로만 나눈다.
# 로그 가지가 멈추거나 실패해도 tee가 계속 읽으므로 명령의 결과는 그대로다.
run() {
    local limit="$1" duration="$2" what="$3" status elapsed limit_us start="${EPOCHREALTIME/./}"
    local timeout_code="" failure_code="" log_start log_ok=0 logfd logpid last
    local -a statuses
    if [[ "$what" == "docker build" ]]; then
        timeout_code=build_timeout
        failure_code=build_failed
    fi
    shift 3
    # 조용한 명령도 단계 로그에서 무엇을 했는지 보이게 명령마다 머리 줄을 쓴다. 실패 요약에는 넣지 않는다.
    printf '==> %s\n' "$what" >> "$work/log" 2>/dev/null || true
    log_start=$(log_size)
    write_filter
    exec {logfd}> >(log_branch)
    logpid=$!
    timeout --kill-after=5s "$limit" "$@" 2>&1 | tee --output-error=warn "/dev/fd/$logfd" | tail -c 2001 > "$work/output" &&
        statuses=("${PIPESTATUS[@]}") || statuses=("${PIPESTATUS[@]}")
    exec {logfd}>&-
    if wait "$logpid"; then
        log_ok=1
    else
        # 이 명령의 남은 출력은 로그에 없다. 전송기가 번호를 하나 건너뛰어 서버가 받지 못한 부분이 있다고 알게 한다.
        : > "$work/log-gap"
    fi
    # 줄바꿈 없이 끝난 출력이 다음 명령의 첫 줄에 붙지 않게 한다.
    last=$(tail -c 1 "$work/log"; printf x)
    if [[ "$last" != $'\nx' && "$last" != x ]]; then
        printf '\n' >> "$work/log" 2>/dev/null || true
    fi
    status="${statuses[0]}"
    if [[ "$status" == 0 ]]; then
        return 0
    fi
    elapsed=$((${EPOCHREALTIME/./} - start))
    # "0.2s" 같은 제한 시간을 마이크로초로 바꾼다.
    limit_us="${limit%s}"
    [[ "$limit_us" == *.* ]] || limit_us+=.
    limit_us="${limit_us}000000"
    local fraction="${limit_us#*.}"
    limit_us=$((10#${limit_us%%.*}${fraction:0:6}))
    # 137은 timeout의 강제 종료일 수도, 메모리 부족 등으로 먼저 죽은 것일 수도 있어 지난 시간으로 가린다.
    if [[ "$status" == 124 ]] || { [[ "$status" == 137 ]] && (( elapsed >= limit_us )); }; then
        fail "$what timed out after $duration" "$timeout_code"
    else
        fail "$what failed: $(failure_output)" "$failure_code"
    fi
    return 1
}

# Git 설정과 작업 트리를 분리해 저장소의 필터·훅을 바깥에서 쓰지 않는다.
fetch_source() {
    local remaining head deadline=$((SECONDS + 300))
    local -a isolated_git=(env -i "PATH=$PATH" "HOME=$work/home" LC_ALL=C GIT_TERMINAL_PROMPT=0
        GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
        git -c protocol.allow=never -c protocol.file.allow=always -c protocol.http.allow=always
        -c protocol.https.allow=always -c core.hooksPath=/dev/null)
    local -a git_tree=("${isolated_git[@]}" --git-dir="$work/git" --work-tree="$work/src")
    mkdir "$work/home" || exit 1
    if ! run 300s 5m0s "fetch repository" "${isolated_git[@]}" clone --quiet --no-checkout \
        --no-local --single-branch --no-recurse-submodules --origin origin --template= \
        --separate-git-dir "$work/git" --branch "$LIFTOFF_BRANCH" -- "$LIFTOFF_REPO_URL" "$work/src"; then
        if grep -Fq -- "Remote branch $LIFTOFF_BRANCH not found" "$work/output"; then
            fail "branch \"$LIFTOFF_BRANCH\" not found on remote" branch_missing
        fi
        return 1
    fi
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then
        fail "fetch repository timed out after 5m0s"
        return 1
    fi
    # --branch가 같은 이름의 태그를 받았더라도 브랜치가 있어야 한다.
    if head=$(timeout "${remaining}s" "${git_tree[@]}" rev-parse --verify "refs/remotes/origin/$LIFTOFF_BRANCH^{commit}" 2>/dev/null); then
        :
    elif [[ "$?" == 124 ]]; then
        fail "fetch repository timed out after 5m0s"
        return 1
    else
        fail "branch \"$LIFTOFF_BRANCH\" not found on remote" branch_missing
        return 1
    fi
    local commit="${LIFTOFF_REQUEST_COMMIT:-$head}"
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then
        fail "fetch repository timed out after 5m0s"
        return 1
    fi
    if ! timeout "${remaining}s" "${git_tree[@]}" cat-file -e "$commit^{commit}" 2>/dev/null; then
        remaining=$((deadline - SECONDS))
        if (( remaining <= 0 )); then
            fail "fetch commit $commit timed out after 5m0s"
            return 1
        fi
        run "${remaining}s" 5m0s "fetch commit $commit" "${git_tree[@]}" fetch --quiet --no-tags \
            --no-recurse-submodules -- origin "$commit" || return 1
    fi
    export LIFTOFF_COMMIT="$commit"
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then
        fail "check out commit $commit timed out after 5m0s"
        return 1
    fi
    run "${remaining}s" 5m0s "check out commit $commit" "${git_tree[@]}" checkout --quiet --detach "$commit" -- || return 1
    # Dockerfile이 .git을 복사해 버전을 계산할 수 있게, 바깥에서 git을 다 쓴 뒤 제자리로 옮긴다.
    rm -- "$work/src/.git" && mv -- "$work/git" "$work/src/.git" || exit 1
}

# 저장소 안의 파일을 가리키는 링크만 허용한다. Docker는 대상이 없거나 밖에 있는 .dockerignore 링크를
# 오류 없이 무시해, 제외하려던 파일이 이미지에 들어간다.
check_link() {
    local path="$1" root target
    [[ -L "$work/src/$path" ]] || return 0
    root=$(realpath -e -- "$work/src") || exit 1
    if ! target=$(realpath -e -- "$work/src/$path" 2>/dev/null); then
        fail "$path is a symbolic link to a missing file at commit $LIFTOFF_COMMIT"
        return 1
    fi
    if [[ "$target" != "$root"/* ]]; then
        fail "$path must not be a symbolic link to a file outside the repository at commit $LIFTOFF_COMMIT"
        return 1
    fi
}

# Git과 BuildKit의 원격 소스 요청도 자격 증명 주소에 닿지 않게 한다.
credential_access() {
    if ! iptables -w 5 "$1" OUTPUT -d 169.254.170.2 -j DROP; then
        fail "could not change CodeBuild credential access"
        return 1
    fi
}

# 순간 오류를 넘기도록 세 번까지 시도한다.
retry_login() {
    local delay
    for delay in 2 5 ""; do
        if "$1"; then return 0; fi
        [[ -z "$delay" ]] || sleep "$delay"
    done
    return 1
}

hub_login() {
    local hub_token
    if ! hub_token=$(aws ssm get-parameter --name "$LIFTOFF_DOCKERHUB_TOKEN_PARAMETER" --with-decryption \
        --query Parameter.Value --output text 2>/dev/null) || [[ -z "$hub_token" ]]; then
        hub_error="Docker Hub 인증 실패: SSM에서 토큰을 읽지 못했습니다"
        return 1
    fi
    remember_login "$LIFTOFF_DOCKERHUB_USERNAME" "$hub_token"
    if ! printf '%s\n' "$hub_token" |
        "${docker_hub[@]}" login --username="$LIFTOFF_DOCKERHUB_USERNAME" --password-stdin >/dev/null 2>&1; then
        hub_error="Docker Hub 인증 실패: 로그인하지 못했습니다"
        return 1
    fi
}

ecr_login() {
    local password
    password=$(aws ecr get-login-password --region "$AWS_REGION" 2>/dev/null) || return 1
    remember_login AWS "$password"
    printf '%s\n' "$password" |
        "${docker_ecr[@]}" login --username AWS --password-stdin "$LIFTOFF_REGISTRY_HOST" >/dev/null 2>&1
}

# 단계가 바뀐 스풀 위치를 적는다. 앞 명령의 로그 가지가 끝난 뒤라 위치가 줄 경계다. 쓰지 못해도 빌드는 계속한다.
set_stage() {
    printf '%s %s\n' "$(log_size)" "$1" >> "$work/stages" 2>/dev/null || true
}

# post는 조각 하나를 보낸다. 응답과 오류는 버린다.
post() {
    local stage="$1" seq="$2" end="$3" file="$4"
    curl -s -o /dev/null --max-time 10 -X POST -H @"$work/log-header" -H 'Content-Type: text/plain; charset=utf-8' \
        --data-binary @"$file" "$log_url?stage=$stage&seq=$seq&end=$end" 2>/dev/null || true
}

# 배경 전송기: 2초마다 스풀의 보내지 않은 부분을 마지막 줄바꿈까지 256KiB씩, 단계가 바뀌는 자리에서 끊어 보낸다.
# 보내지 못한 조각은 다시 보내지 않고, 안 보낸 양이 4MiB를 넘으면 앞을 건너뛴다(번호를 건너뛰어 서버가 안다).
# 로그를 보내지 않을 때도 돌며 스풀의 디스크 공간을 돌려준다. 멈춤 표시가 생기면 남은 것과 끝 표시를 보내고 끝난다.
# 실패는 빌드에 영향을 주지 않는다.
send_logs() {
    local sent=0 released=0 seq=1 size stop stage limit len lines sent_stage="" boundary offset name
    # 배경 subshell이라 빌드 쪽 옵션과 무관하다. head가 먼저 닫아 tail이 SIGPIPE로 끝나는 파이프가 있으므로 errexit를 끈다.
    set +e
    : > "$work/empty"
    while :; do
        stop=0
        [[ -e "$work/log-stop" ]] && stop=1
        size=$(log_size)
        if [[ -z "$log_url" ]]; then
            sent=$size
        else
            send_pending
        fi
        release_spool
        if (( stop )); then
            [[ -z "$log_url" ]] || post "$sent_stage" "$seq" 1 "$work/empty"
            : > "$work/log-done"
            return 0
        fi
        for _ in {1..20}; do
            [[ -e "$work/log-stop" ]] && break
            sleep 0.1
        done
    done
}

# send_pending은 send_logs의 지역 변수로 지금까지 쌓인 부분을 보낸다.
send_pending() {
    if [[ -e "$work/log-gap" ]]; then
        rm -f "$work/log-gap"
        seq=$(( seq + 1 ))
    fi
    if (( size - sent > 4194304 )); then
        sent=$(( size - 4194304 ))
        sent=$(( sent + $(tail -c +"$((sent + 1))" "$work/log" | head -n 1 | wc -c) ))
        seq=$(( seq + 1 ))
    fi
    while :; do
        stage=source boundary=$size
        while read -r offset name; do
            if (( offset <= sent )); then stage=$name; elif (( offset < boundary )); then boundary=$offset; fi
        done < <(cat "$work/stages" 2>/dev/null)
        limit=$(( boundary - sent < 262144 ? boundary - sent : 262144 ))
        tail -c +"$((sent + 1))" "$work/log" | head -c "$limit" > "$work/window"
        lines=$(tr -dc '\n' < "$work/window" | wc -c)
        len=0
        (( lines == 0 )) || len=$(head -n "$lines" "$work/window" | wc -c)
        if (( len == 0 )); then
            # 출력이 없어도 단계가 바뀐 것은 알린다.
            if [[ "$stage" != "$sent_stage" ]]; then
                post "$stage" "$seq" 0 "$work/empty"
                seq=$(( seq + 1 )) sent_stage=$stage
            fi
            return 0
        fi
        head -c "$len" "$work/window" > "$work/chunk"
        post "$stage" "$seq" 0 "$work/chunk"
        seq=$(( seq + 1 )) sent=$(( sent + len )) sent_stage=$stage
    done
}

# release_spool은 보냈거나 건너뛴 앞부분의 디스크 공간을 돌려준다(구멍 뚫기). 파일 크기와 바이트 위치는 그대로라 위치로
# 읽는 쪽은 바뀌지 않는다. 실패 요약에 쓸 끝 1MiB는 남긴다. 파일 시스템이 지원하지 않으면 그대로 둔다.
release_spool() {
    local upto=$(( sent < size - 1048576 ? sent : size - 1048576 ))
    upto=$(( upto / 65536 * 65536 ))
    (( upto > released )) || return 0
    fallocate --punch-hole --offset "$released" --length "$(( upto - released ))" "$work/log" 2>/dev/null && released=$upto
}

start_logs() {
    [[ -n "$log_token" ]] || log_url=
    if [[ -n "$log_url" ]]; then
        (umask 077 && printf 'Authorization: Bearer %s\n' "$log_token" > "$work/log-header") || log_url=
    fi
    send_logs > /dev/null 2>&1 &
    sender_pid=$!
}

# 전송기에 멈춤 표시를 남긴다. 로그를 보내면 남은 로그와 끝 표시를 보내기를 post_build 명령(finish_logs.sh)에 넘겨,
# 그 대기가 build 단계의 시간(빌드 사용량)과 결과에 들어가지 않게 한다. 보내지 않으면 바로 끝나므로 여기서 기다린다.
stop_logs() {
    [[ -n "${sender_pid:-}" ]] || return 0
    : > "$work/log-stop" 2>/dev/null || true
    if [[ -n "$log_url" ]] &&
        (umask 077 && printf '%s %s\n' "$sender_pid" "$work" > "${TMPDIR:-/tmp}/liftoff-log-sender") 2>/dev/null; then
        logs_handed_off=1
        return 0
    fi
    timeout 3s tail --pid="$sender_pid" -f /dev/null > /dev/null 2>&1 || true
    kill "$sender_pid" 2>/dev/null || true
    wait "$sender_pid" 2>/dev/null || true
    sender_pid=
}

main() {
    # 로그에서 가릴 값이다. 로그인할 때 그 값을 더하고, 로그 토큰은 처음부터 넣는다.
    local -a secrets=()
    [[ -z "$log_token" ]] || remember_secret "$log_token"
    # DOCKER-USER를 실제로 거칠 때만 내부 빌드를 허용한다.
    if ! iptables -w 5 -C FORWARD -j DOCKER-USER ||
       ! iptables -w 5 -I DOCKER-USER -d 169.254.169.254 -j DROP ||
       ! iptables -w 5 -I DOCKER-USER -d 169.254.170.2 -j DROP ||
       ! iptables -w 5 -I INPUT -i docker0 -m conntrack --ctstate NEW -j DROP ||
       ! iptables -w 5 -I OUTPUT -d 169.254.169.254 -j DROP ||
       ! iptables -w 5 -I OUTPUT -p tcp --dport 2375 -m addrtype --dst-type LOCAL -j DROP; then
        fail "build network isolation failed"
        return
    fi

    credential_access -I || return 0
    set_stage source
    fetch_source || return 0
    set_stage build
    for path in Dockerfile .dockerignore Dockerfile.dockerignore; do
        check_link "$path" || return 0
    done
    if [[ ! -f "$work/src/Dockerfile" ]]; then
        fail "Dockerfile not found at commit $LIFTOFF_COMMIT" dockerfile_missing
        return
    fi

    credential_access -D || return 0
    mkdir "$work/hub" "$work/ecr"
    # buildx가 빌드 밖에서 사용자 저장소에 git을 실행하지 않게 한다.
    local -a docker_hub=(env -i "PATH=$PATH" "HOME=$work/home" "DOCKER_CONFIG=$work/hub" DOCKER_BUILDKIT=1
        BUILDX_GIT_INFO=false docker)
    local -a docker_ecr=(env -i "PATH=$PATH" "HOME=$work/home" "DOCKER_CONFIG=$work/ecr" docker)
    local hub_error
    if ! retry_login hub_login; then
        fail "$hub_error"
        return
    fi

    credential_access -I || return 0
    run "$LIFTOFF_BUILD_SECONDS" "$LIFTOFF_BUILD_DURATION" "docker build" \
        "${docker_hub[@]}" build --provenance=false --tag "$LIFTOFF_IMAGE" \
        --build-arg "LIFTOFF_COMMIT_SHA=$LIFTOFF_COMMIT" \
        --build-arg "LIFTOFF_DEPLOYMENT_ID=$LIFTOFF_DEPLOYMENT_ID" \
        --label "dev.liftoff.app=$LIFTOFF_APP_NAME" \
        --label "dev.liftoff.app-id=$LIFTOFF_APP_ID" \
        --label "dev.liftoff.deployment-id=$LIFTOFF_DEPLOYMENT_ID" \
        "$work/src" || return 0

    credential_access -D || return 0
    if ! retry_login ecr_login; then
        fail "ECR authentication failed"
        return
    fi
    run 600s 10m0s "docker push" "${docker_ecr[@]}" push "$LIFTOFF_IMAGE" || return 0
    export LIFTOFF_RESULT=succeeded
}
start_logs
main
stop_logs
