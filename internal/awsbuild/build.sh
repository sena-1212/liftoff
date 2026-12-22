set -e
set -o pipefail
export LC_ALL=C
unset LIFTOFF_FAILURE_CODE LIFTOFF_COMMIT LIFTOFF_FAILURE LIFTOFF_RESULT

# 로그 API 주소·토큰·로그 처리기 해시는 지역 변수로 옮기고 자식 환경에서 뺀다.
log_url="${LIFTOFF_LOG_URL:-}" log_token="${LIFTOFF_LOG_TOKEN:-}" helper_sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
unset LIFTOFF_LOG_URL LIFTOFF_LOG_TOKEN LIFTOFF_LOG_HELPER_SHA256
logs_wanted="" log_dir="" helper="" log_stage=source

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# main의 지역 배열에 로그인에 쓴 값만 모은다. 자식 환경에는 내보내지 않는다.
remember_login() {
    local user="$1" password="$2" value encoded
    (( ${#password} >= 6 )) || return 0
    secrets+=("$password")
    for value in "$password" "$user:$password"; do
        encoded=$(printf '%s' "$value" | base64 -w 0) || exit 1
        secrets+=("$encoded" "${encoded%%=*}")
        encoded="${encoded//+/-}"
        encoded="${encoded//\//_}"
        secrets+=("$encoded" "${encoded%%=*}")
    done
    # 로그 처리기에도 넘긴다. 넘기지 못하면 가리지 못하므로 이 뒤로는 로그를 보내지 않는다(끝 표시도 보내지 않아 받지
    # 못한 부분이 있다고 보인다).
    if [[ -n "$helper" ]] && ! printf 'basic\0%s\0%s\0' "$user" "$password" >> "$log_dir/secrets"; then
        helper=""
        rm -f -- "$log_dir/helper"
    fi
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

# 로그를 켠 빌드의 실패 출력이다. 로그 처리기가 끝까지 읽었으면 처리기가 가린 요약이고, 아니면(처리기를 받지 못함,
# 도중에 끝남) 출력을 남기지 않는다. 가리기 전 출력은 빌더 밖(CodeBuild 기록 포함)으로 나가지 않는다.
helper_output() {
    if [[ -s "$work/result" ]]; then
        printf ': %s' "$(tail -n +2 "$work/result")"
    fi
}

# 실패 이유에 남길 출력(": <출력>")이다. 로그를 끈 빌드는 로그인 값을 가린 끝부분이다. 앞이 잘렸으면 ...를 붙인다.
# run이 2001바이트까지 남겨 잘렸는지 알 수 있다. 잘린 자리의 깨진 UTF-8은 서버가 지운다.
failure_output() {
    local text
    if [[ -n "$logs_wanted" ]]; then
        helper_output
        return 0
    fi
    text=$(tail -c 2000 "$work/output")
    text=$(redact_output "$text")
    text="${text#"${text%%[![:space:]]*}"}"
    text="${text%"${text##*[![:space:]]}"}"
    if [[ -z "$text" ]]; then
        printf ': (no output)'
    elif (( $(wc -c < "$work/output") > 2000 )); then
        printf ': ...%s' "$text"
    else
        printf ': %s' "$text"
    fi
}

# 빌드 원문은 작업 출력(CloudWatch)으로 보내지 않는다. 로그를 켰으면 tee로 로그 처리기에도 넘긴다. 처리기가 멈추거나
# 죽어도 tee가 계속 읽으므로 명령의 결과는 그대로다. 종료값은 명령의 것(PIPESTATUS[0])을 쓴다.
run() {
    local limit="$1" duration="$2" what="$3" status elapsed limit_us start="${EPOCHREALTIME/./}"
    local timeout_code="" failure_code="" logfd="" logpid="" sink=/dev/null
    local -a statuses
    if [[ "$what" == "docker build" ]]; then
        timeout_code=build_timeout
        failure_code=build_failed
    fi
    shift 3
    rm -f -- "$work/result"
    if [[ -n "$helper" ]]; then
        exec {logfd}> >(exec "$helper" pipe --dir "$log_dir" --stage "$log_stage" --what "$what" --result "$work/result" > /dev/null 2>&1)
        logpid=$! sink=/dev/fd/$logfd
    else
        exec {logfd}> /dev/null
    fi
    # 명령에는 처리기로 가는 fd를 넘기지 않는다. 명령이 남긴 프로세스가 쥐고 있어도 처리기가 입력 끝을 본다.
    timeout --kill-after=5s "$limit" "$@" {logfd}>&- 2>&1 | tee --output-error=warn "$sink" 2>/dev/null | tail -c 2001 > "$work/output" &&
        statuses=("${PIPESTATUS[@]}") || statuses=("${PIPESTATUS[@]}")
    exec {logfd}>&-
    # 처리기가 끝까지 읽지 못했으면 이 명령의 남은 출력은 로그에 없다. 다음 번호를 건너뛰어 서버가 알게 한다.
    if [[ -n "$logpid" ]] && ! wait "$logpid"; then
        rm -f -- "$work/result"
        : > "$log_dir/gap" 2>/dev/null || true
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
        # 로그 처리기가 원문으로 분류했으면 그 코드를 쓴다(비어 있으면 Docker·빌드 머신 문제).
        if [[ -n "$failure_code" && -s "$work/result" ]]; then
            failure_code=$(head -n 1 "$work/result")
        fi
        fail "$what failed$(failure_output)" "$failure_code"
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

main() {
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
    fetch_source || return 0
    log_stage=build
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
    local -a secrets=()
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

# 로그 처리기를 받는다. 일시적 오류는 curl이 다시 시도하고, 기다림은 모두 합쳐 약 1분으로 묶는다.
download_helper() {
    curl --fail --silent --connect-timeout 5 --max-time 15 --retry 3 --retry-max-time 45 \
        -H @"$log_dir/header" -o "$log_dir/helper" "$log_url/helper" > /dev/null 2>&1
}

# 로그를 켠 빌드는 서버에서 로그 처리기(cmd/liftoff-buildlog)를 받아 SHA-256을 확인한다. 받지 못하거나 다르면 로그
# 없이 빌드하고, 실패 이유에는 출력을 남기지 않는다(helper_output). 로그 폴더는 post_build(finish_logs.sh)가 지운다.
start_logs() {
    local sum
    [[ -n "$log_url" && -n "$log_token" && -n "$helper_sha" ]] || return 0
    logs_wanted=1
    log_dir=$(mktemp -d) && printf '%s\n' "$log_dir" > "${TMPDIR:-/tmp}/liftoff-build-log" &&
        (umask 077 && printf '%s' "$log_url" > "$log_dir/url" && printf '%s' "$log_token" > "$log_dir/token" &&
            printf 'Authorization: Bearer %s\n' "$log_token" > "$log_dir/header" && : > "$log_dir/secrets" &&
            { [[ -z "${LIFTOFF_REGISTRY_HOST:-}" ]] || printf 'registry\0%s\0' "$LIFTOFF_REGISTRY_HOST" >> "$log_dir/secrets"; }) &&
        download_helper && sum=$(sha256sum "$log_dir/helper") && [[ "${sum%% *}" == "$helper_sha" ]] && chmod 700 "$log_dir/helper" ||
        { [[ -z "$log_dir" ]] || rm -f -- "$log_dir/helper"; return 0; }
    helper=$log_dir/helper
}
start_logs
main
