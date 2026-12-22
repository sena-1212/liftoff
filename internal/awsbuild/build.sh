set -e
set -o pipefail
export LC_ALL=C
unset LIFTOFF_FAILURE_CODE LIFTOFF_COMMIT LIFTOFF_FAILURE LIFTOFF_RESULT

# 로그 전송 주소와 토큰은 지역 변수로 옮기고 자식 환경에서 뺀다.
log_url="${LIFTOFF_LOG_URL:-}"
log_token="${LIFTOFF_LOG_TOKEN:-}"
# 로그 가지의 가상 메모리 상한(KiB)이다. 빌더는 넘기지 않고, 시험이 작게 줄일 때만 쓴다.
log_memory_kb="${LIFTOFF_LOG_MEMORY_KB:-524288}"
unset LIFTOFF_LOG_URL LIFTOFF_LOG_TOKEN LIFTOFF_LOG_MEMORY_KB

work=$(mktemp -d)
trap '[[ -z "${sender_pid:-}" ]] || kill "$sender_pid" 2>/dev/null; rm -rf -- "$work"' EXIT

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

# 실패 이유에 남길 출력이다. 앞이 잘렸으면 ...를 붙인다. run이 2001바이트까지 남겨 잘렸는지 알 수 있다.
# 잘린 자리의 깨진 UTF-8은 서버가 지운다.
failure_output() {
    local text
    text=$(tail -c 2000 "$work/output")
    text=$(redact_output "$text")
    text="${text#"${text%%[![:space:]]*}"}"
    text="${text%"${text##*[![:space:]]}"}"
    if [[ -z "$text" ]]; then
        printf '(no output)'
    elif (( $(wc -c < "$work/output") > 2000 )); then
        printf '...%s' "$text"
    else
        printf '%s' "$text"
    fi
}

# 로그 가지: 원문을 빌더가 아는 비밀값(긴 것부터)으로 가려 스풀에 줄로 덧붙인다(build_log.sh). 형식 규칙·여러 줄 개인
# 키·64KiB 나누기는 서버가 deploy.LogStream으로 한 번에 한다. awk가 한 줄을 통째로 들고 있으므로 가상 메모리를 제한한다.
# 넘거나 스풀에 쓰지 못하면 이 가지만 끝난다.
log_branch() (
    ulimit -v "$log_memory_kb" 2>/dev/null
    log_writer "$1" "$work/secrets"
)

# 빌드 원문은 작업 출력(CloudWatch)으로 보내지 않는다. 분류용 원문 끝부분과 로그 가지로만 나눈다. 로그 가지가 멈추거나
# 실패해도 tee가 계속 읽으므로 명령의 결과는 그대로다.
run() {
    local limit="$1" duration="$2" what="$3" status elapsed limit_us start="${EPOCHREALTIME/./}"
    local timeout_code="" failure_code="" logfd="" logpid="" sink=/dev/null
    local -a statuses
    if [[ "$what" == "docker build" ]]; then
        timeout_code=build_timeout
        failure_code=build_failed
    fi
    shift 3
    if [[ -n "$log_url" ]]; then
        local value
        (umask 077 && for value in "${secrets[@]}"; do
            [[ -z "$value" ]] || printf '%s %s\n' "${#value}" "$value"
        done | sort -rn | cut -d ' ' -f 2- > "$work/secrets")
        exec {logfd}> >(log_branch "$what")
        logpid=$! sink=/dev/fd/$logfd
    fi
    timeout --kill-after=5s "$limit" "$@" 2>&1 | tee --output-error=warn "$sink" | tail -c 2001 > "$work/output" &&
        statuses=("${PIPESTATUS[@]}") || statuses=("${PIPESTATUS[@]}")
    if [[ -n "$logpid" ]]; then
        exec {logfd}>&-
        # 이 명령의 남은 출력은 로그에 없다. 전송기가 번호를 하나 건너뛰어 서버가 받지 못한 부분이 있다고 알게 한다.
        wait "$logpid" || { : > "$log_dir/gap"; } 2>/dev/null || true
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

# 단계가 바뀐 자리(다음 세그먼트 번호)를 적는다. 쓰지 못해도 빌드는 계속한다.
set_stage() {
    [[ -n "$log_url" ]] || return 0
    printf '%s %s\n' "$(cat "$log_dir/next" 2>/dev/null || echo 0)" "$1" >> "$log_dir/stages" 2>/dev/null || true
}

# 로그를 켜면 로그 폴더를 만들고 배경 전송기를 띄운다. 로그 폴더는 post_build(finish_logs.sh)가 지운다.
start_logs() {
    if [[ -z "$log_url" || -z "$log_token" ]] || ! log_dir=$(mktemp -d) ||
        ! (umask 077 && mkdir "$log_dir/spool" && printf '%s' "$log_url" > "$log_dir/url" &&
            printf 'Authorization: Bearer %s\n' "$log_token" > "$log_dir/header" && printf '0 0 1 source 0\n' > "$log_dir/state" &&
            printf '%s\n' "$log_dir" > "${TMPDIR:-/tmp}/liftoff-build-log"); then
        log_url=
        return 0
    fi
    (set +e; while :; do log_send; sleep 2; done) > /dev/null 2>&1 &
    sender_pid=$!
}

# build 단계가 끝나면 배경 전송기를 멈춘다. 남은 줄과 끝 표시는 post_build가 저장된 위치부터 보내므로, 그 대기는 build
# 단계의 시간(빌드 사용량)에 들지 않는다.
stop_logs() {
    [[ -n "${sender_pid:-}" ]] || return 0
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
