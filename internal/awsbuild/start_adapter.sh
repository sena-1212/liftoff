# AWS CodeBuild의 pre_build 단계 어댑터다. 함수의 약속은 internal/buildscript의 StartLogs에 있다.
# CodeBuild 역할로 ECR에 로그인해 받는다.
fetch_helper() {
    local image="$1" dest="$2" id status
    export DOCKER_CONFIG="${dest%/*}/docker"
    mkdir -p -- "$DOCKER_CONFIG" &&
        timeout 30s aws ecr get-login-password --region "$AWS_REGION" 2>/dev/null |
        timeout 30s docker login --username AWS --password-stdin "${image%%/*}" > /dev/null 2>&1 &&
        timeout 120s docker pull --quiet "$image" > /dev/null 2>&1 &&
        id=$(timeout 30s docker create "$image" 2>/dev/null) || { rm -rf -- "$DOCKER_CONFIG"; return 1; }
    timeout 30s docker cp "$id:/liftoff-buildlog" "$dest" > /dev/null 2>&1
    status=$?
    timeout 30s docker rm --force "$id" > /dev/null 2>&1
    rm -rf -- "$DOCKER_CONFIG"
    return "$status"
}

# ECR 호스트는 <계정>.dkr.ecr.<리전>.amazonaws.com이라 계정은 첫 점 앞이다.
registry_account() {
    printf '%s' "${1%%.*}"
}

