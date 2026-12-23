# 외부 빌더의 build 단계 스크립트 중 클라우드와 무관한 부분이다. 클라우드별 어댑터(buildscript.Build) 뒤에 붙어 실행된다.
set -e
set -o pipefail
export LC_ALL=C
unset LIFTOFF_FAILURE_CODE LIFTOFF_COMMIT LIFTOFF_FAILURE LIFTOFF_RESULT LIFTOFF_FAILURE_CLASSIFIED LIFTOFF_LOG_HELPER_FAILURE

# 로그 API 주소가 있으면 로그를 켠 빌드다. 처리기(cmd/liftoff-buildlog)는 pre_build(start_logs.sh)가 받아 두고, 빌드마다 하나
# 뜨는 전송 프로세스(serve)가 로그 폴더의 스풀에서 가린 줄을 읽어 보낸다. 명령(run)과 가릴 값 등록(secret)은 로그 폴더의
# 파일만 쓰고 serve를 기다리지 않는다. 처리기를 받지 못했으면 로그 없이 빌드하고, 가리기 전 출력은 남기지 않는다. 로그 설정은
# 자식 환경에서 뺀다.
logs_wanted="${LIFTOFF_LOG_URL:+1}" helper="" log_socket="" log_stage=source run_code=""
unset LIFTOFF_LOG_URL LIFTOFF_LOG_TOKEN LIFTOFF_LOG_HELPER_IMAGE LIFTOFF_LOG_HELPER_SHA256
# 저장소 자격 증명을 받는 주소다. 없으면 인증 없이 받는다. 자식 환경에서 뺀다. 이 빌드의 신원 증명(source_proof)과 함께 보낸다.
source_url="${LIFTOFF_SOURCE_URL:-}" source_proof=""
unset LIFTOFF_SOURCE_URL
if [[ -n "$logs_wanted" ]] && log_dir=$(cat -- "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null) && [[ -x "$log_dir/helper" ]]; then
    helper=$log_dir/helper
    [[ ! -S "$log_dir/s" ]] || log_socket=$log_dir/s
fi
# 로그를 켰는데 처리기 없이 빌드하면 서버가 알 수 있게 까닭을 내보낸다. pre_build가 남긴 것이 없으면 not_prepared다.
if [[ -n "$logs_wanted" && -z "$helper" ]]; then
    LIFTOFF_LOG_HELPER_FAILURE=$(cat -- "${log_dir:-/nonexistent}/failure" 2>/dev/null) || LIFTOFF_LOG_HELPER_FAILURE=not_prepared
    export LIFTOFF_LOG_HELPER_FAILURE
fi

# 이 뒤의 명령은 로그를 넘기지 않는다. 소켓 이름을 바꾸면 전송 프로세스는 더 받지 않고 남은 조각을 끝 표시 없이 보낸다
# (받지 못한 부분이 있다고 보인다). post_build는 바꾼 이름으로 다 보내기를 기다리고 log_halted를 내보낸다. 처리기는 계속
# 명령을 실행하고 분류하지만, 가릴 값을 읽지 않으므로 요약은 남기지 않는다.
stop_logs() {
    [[ -z "$log_socket" ]] || mv -f -- "$log_socket" "$log_socket.halted" 2>/dev/null || rm -f -- "$log_socket"
    log_socket=""
}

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
    # 로그 폴더의 가릴 값 파일에도 덧붙인다. 덧붙이지 못하면 가리지 못하므로 이 뒤로는 로그를 넘기지 않는다.
    if [[ -n "$log_socket" ]] &&
        ! printf '%s' "$password" | "$helper" secret --socket "$log_socket" --user "$user" > /dev/null 2>&1; then
        stop_logs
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

# 로그를 끈 빌드가 실패 이유에 남길 출력이다. 앞이 잘렸으면 ...를 붙인다. run이 2001바이트까지 남겨 잘렸는지 알 수 있다.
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

# 명령을 제한 시간 안에서 실행한다. 빌드 원문은 빌더의 작업 출력으로 내보내지 않는다.
run() {
    local limit="$1" duration="$2" what="$3" status elapsed limit_us start="${EPOCHREALTIME/./}"
    local timeout_code="" failure_code="" outcome="" code="" shipped="" summary
    run_code="" run_timed_out=""
    if [[ "$what" == "docker build" ]]; then
        timeout_code=build_timeout
        failure_code=build_failed
    fi
    shift 3
    if [[ -n "$helper" ]]; then
        run_helper "$limit" "$duration" "$what" "$timeout_code" "$failure_code" "$@"
        return
    fi
    if timeout --kill-after=5s "$limit" "$@" 2>&1 | tail -c 2001 > "$work/output"; then
        return 0
    else
        status=$?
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
        run_timed_out=1
        fail "$what timed out after $duration" "$timeout_code"
    elif [[ -n "$logs_wanted" ]]; then
        # 로그를 켰지만 처리기를 받지 못했다. 가리지 못하므로 출력 없이 남기고, 분류하지 못하므로 Liftoff 쪽 문제로 본다(면제).
        fail "$what failed"
    else
        fail "$what failed: $(failure_output)" "$failure_code"
    fi
    return 1
}

# 처리기가 명령을 자식으로 실행해 종료값과 시간 초과를 직접 재고, 원문 끝으로 분류하고, 가린 줄을 스풀에 쓴다.
# 결과 파일은 결과, 사유 코드, 로그를 끝까지 넘겼는지, 가린 요약 순서다.
run_helper() {
    local limit="$1" duration="$2" what="$3" timeout_code="$4" failure_code="$5"
    shift 5
    rm -f -- "$work/result"
    if ! "$helper" run --socket "$log_socket" --stage "$log_stage" --what "$what" --timeout "$limit" \
            --result "$work/result" -- "$@" > /dev/null 2>&1 ||
        ! { read -r outcome && read -r code && read -r shipped; } < "$work/result" 2>/dev/null; then
        # 처리기가 결과를 내지 못했다(명령을 시작하지 못했거나 처리기가 비정상으로 끝남). 빌더 쪽 문제로 본다(면제).
        stop_logs
        export LIFTOFF_LOG_HELPER_FAILURE=run_failed
        fail "$what failed"
        return 1
    fi
    [[ "$shipped" == 1 ]] || stop_logs
    case "$outcome" in
    ok)
        return 0 ;;
    timeout)
        run_timed_out=1
        fail "$what timed out after $duration" "$timeout_code"
        return 1 ;;
    esac
    run_code=$code
    [[ -z "$failure_code" ]] || failure_code=$code
    summary=$(tail -n +4 -- "$work/result")
    fail "$what failed${summary:+: $summary}" "$failure_code"
    export LIFTOFF_FAILURE_CLASSIFIED=1
    return 1
}

# 서버에 보낼 이 빌드의 신원 증명을 만든다.
prove_source_build() {
    local host="${source_url#*://}"
    source_proof=$(prove_build "${host%%/*}") && [[ -n "$source_proof" ]]
}

# 서버에 저장소 자격 증명을 한 번 요청한다. source_status(연결하지 못했으면 000), source_code(응답의 error.code), source_answer
# (자격 증명), source_retry_after를 정한다. 증명은 표준 입력으로 넘겨 프로세스 목록에 보이지 않게 하고, 응답은 파일에 쓰지 않는다.
# 증명을 만들지 못했으면 서버가 거절하고 로그에 남기도록 증명이 아닌 값을 보낸다.
request_source_credential() {
    local response
    source_status=000 source_code="" source_answer="" source_retry_after=0
    response=$(printf 'header = "Authorization: Bearer %s"\n' "${source_proof:-unproven}" |
        curl --silent --config - --request POST --max-time "$1" --write-out '\n%{http_code} %header{retry-after}' \
            -- "$source_url" 2>/dev/null) || return 0
    if [[ "${response##*$'\n'}" =~ ^([0-9]{3})\ ([0-9]{0,4}) ]]; then
        source_status=${BASH_REMATCH[1]} source_retry_after=$((10#0${BASH_REMATCH[2]}))
    fi
    response="${response%$'\n'*}"
    if [[ "$source_status" == 200 ]]; then
        source_answer=$(printf '%s' "$response" | jq -r '.token | strings' 2>/dev/null) || source_answer=""
    else
        source_code=$(printf '%s' "$response" | jq -r '.error.code | strings' 2>/dev/null) || source_code=""
    fi
}

# 소스를 받을 자격 증명을 받아 git의 helper만 읽는 파일에 둔다. 시도 횟수와 합친 시간은 에이전트(internal/agent/source.go)와 같다.
# 이 경로를 모르는 서버(이전 버전으로 되돌린 서버)거나 신원을 인정받지 못했으면(까닭은 서버 로그에 남는다) 인증 없이 받는다.
# 그러면 비공개 저장소만 실패하고 공개 저장소는 계속 배포된다.
get_source_credential() {
    local attempt delay remaining deadline=$((SECONDS + 120))
    [[ -n "$source_url" ]] || return 0
    [[ -z "$source_proof" ]] || remember_login build "$source_proof"
    for attempt in 1 2 3 4 5; do
        remaining=$((deadline - SECONDS))
        (( remaining > 0 )) || break
        request_source_credential "$remaining"
        case "$source_status:$source_code" in
        200:*)
            if [[ -z "$source_answer" ]]; then
                fail "the server returned no repository credential"
                return 1
            fi
            remember_login x-access-token "$source_answer"
            (umask 077 && printf 'username=x-access-token\npassword=%s\n' "$source_answer" > "$work/credential") || exit 1
            return 0 ;;
        *:access_lost)
            fail "repository access lost" access_lost
            return 1 ;;
        404: | 401:invalid_build_identity)
            return 0 ;;
        000:* | 429:* | 5??:*) ;;
        *)
            fail "the server refused the repository credential (status $source_status)"
            return 1 ;;
        esac
        delay=$((1 << attempt))
        (( delay >= source_retry_after )) || delay=$source_retry_after
        (( attempt < 5 && SECONDS + delay < deadline )) || break
        sleep "$delay"
    done
    if [[ "$source_code" == github_unavailable ]]; then
        fail "could not get the repository credential from GitHub" github_unavailable
    else
        fail "could not get the repository credential from the server"
    fi
    return 1
}

# 자격 증명을 받은 뒤에 접근이 끊겨 git이 실패했을 수 있다. 한 번 더 요청해 접근이 끊긴 것이면 실패 사유를 바꾼다.
check_source_access() {
    [[ -f "$work/credential" && -z "$run_timed_out" ]] || return 0
    request_source_credential 30
    [[ "$source_code" != access_lost ]] || fail "repository access lost" access_lost
}

# Git 설정과 작업 트리를 분리해 저장소의 필터·훅을 바깥에서 쓰지 않는다.
fetch_source() {
    local remaining head deadline=$((SECONDS + 300))
    local -a isolated_git=(env -i "PATH=$PATH" "HOME=$work/home" LC_ALL=C GIT_TERMINAL_PROMPT=0
        GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
        git -c protocol.allow=never -c protocol.file.allow=always -c protocol.http.allow=always
        -c protocol.https.allow=always -c core.hooksPath=/dev/null)
    # 자격 증명은 저장소의 호스트에 접속할 때 파일에서 읽는다. 주소, 명령 인자, 저장소의 .git/config에 남지 않는다.
    if [[ -f "$work/credential" && "$LIFTOFF_REPO_URL" =~ ^https?://[^/]+ ]]; then
        isolated_git+=(-c "credential.${BASH_REMATCH[0]}.helper=!f() { [ \"\$1\" != get ] || cat \"\$HOME/../credential\"; }; f")
    fi
    local -a git_tree=("${isolated_git[@]}" --git-dir="$work/git" --work-tree="$work/src")
    mkdir "$work/home" || exit 1
    if ! run 300s 5m0s "fetch repository" "${isolated_git[@]}" clone --quiet --no-checkout \
        --no-local --single-branch --no-recurse-submodules --origin origin --template= \
        --separate-git-dir "$work/git" --branch "$LIFTOFF_BRANCH" -- "$LIFTOFF_REPO_URL" "$work/src"; then
        if [[ "$run_code" == branch_missing ]] ||
            grep -Fqs -- "Remote branch $LIFTOFF_BRANCH not found" "$work/output"; then
            fail "branch \"$LIFTOFF_BRANCH\" not found on remote" branch_missing
        else
            check_source_access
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
            --no-recurse-submodules -- origin "$commit" || { check_source_access; return 1; }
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
    if ! hub_token=$(read_hub_token) || [[ -z "$hub_token" ]]; then
        hub_error="Docker Hub 인증 실패: ${secret_store_name}에서 토큰을 읽지 못했습니다"
        return 1
    fi
    remember_login "$LIFTOFF_DOCKERHUB_USERNAME" "$hub_token"
    if ! printf '%s\n' "$hub_token" |
        "${docker_hub[@]}" login --username="$LIFTOFF_DOCKERHUB_USERNAME" --password-stdin >/dev/null 2>&1; then
        hub_error="Docker Hub 인증 실패: 로그인하지 못했습니다"
        return 1
    fi
}

registry_login() {
    local password
    password=$(read_registry_password) || return 1
    remember_login "$registry_user" "$password"
    printf '%s\n' "$password" |
        "${docker_registry[@]}" login --username "$registry_user" --password-stdin "$LIFTOFF_REGISTRY_HOST" >/dev/null 2>&1
}

main() {
    # DOCKER-USER를 실제로 거칠 때만 내부 빌드를 허용한다.
    if ! iptables -w 5 -C FORWARD -j DOCKER-USER ||
       ! iptables -w 5 -I DOCKER-USER -d 169.254.169.254 -j DROP ||
       ! block_build_credentials ||
       ! iptables -w 5 -I INPUT -i docker0 -m conntrack --ctstate NEW -j DROP ||
       ! iptables -w 5 -I OUTPUT -p tcp --dport 2375 -m addrtype --dst-type LOCAL -j DROP; then
        fail "build network isolation failed"
        return
    fi

    # 증명은 빌더의 자격 증명으로 만들므로 주소를 막기 전에 한다. 사용자 저장소는 아직 받지 않았다.
    [[ -z "$source_url" ]] || retry_login prove_source_build || source_proof=""
    credential_access -I || return 0
    local -a secrets=()
    get_source_credential || return 0
    local fetched=1
    fetch_source || fetched=""
    # 이 뒤의 명령(docker build 등)은 자격 증명에 닿지 않는다.
    rm -f -- "$work/credential"
    [[ -n "$fetched" ]] || return 0
    log_stage=build
    for path in Dockerfile .dockerignore Dockerfile.dockerignore; do
        check_link "$path" || return 0
    done
    if [[ ! -f "$work/src/Dockerfile" ]]; then
        fail "Dockerfile not found at commit $LIFTOFF_COMMIT" dockerfile_missing
        return
    fi

    credential_access -D || return 0
    mkdir "$work/hub" "$work/registry"
    # buildx가 빌드 밖에서 사용자 저장소에 git을 실행하지 않게 한다.
    local -a docker_hub=(env -i "PATH=$PATH" "HOME=$work/home" "DOCKER_CONFIG=$work/hub" DOCKER_BUILDKIT=1
        BUILDX_GIT_INFO=false docker)
    local -a docker_registry=(env -i "PATH=$PATH" "HOME=$work/home" "DOCKER_CONFIG=$work/registry" docker)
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
    if ! retry_login registry_login; then
        fail "$registry_name authentication failed"
        return
    fi
    run 600s 10m0s "docker push" "${docker_registry[@]}" push "$LIFTOFF_IMAGE" || return 0
    export LIFTOFF_RESULT=succeeded
}
main
