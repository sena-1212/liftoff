# AWS CodeBuild의 pre_build 단계 어댑터다. 함수의 약속은 internal/buildscript의 StartLogs에 있다.
# CodeBuild 역할로 ECR에 로그인해 받는다.
fetch_helper() {
    local image="$1" dest="$2"
    # 부르는 쪽이 전체 제한 시간을 두므로 단계마다 timeout을 두지 않는다. 시간이 지나 TERM을 받아도 컨테이너는 지운다.
    id=""
    trap '[[ -z "$id" ]] || docker rm --force "$id" > /dev/null 2>&1' EXIT
    trap 'exit 1' TERM
    export DOCKER_CONFIG="${dest%/*}/docker"
    mkdir -p -- "$DOCKER_CONFIG" &&
        aws ecr get-login-password --region "$AWS_REGION" 2>/dev/null |
        docker login --username AWS --password-stdin "${image%%/*}" > /dev/null 2>&1 &&
        docker pull --quiet "$image" > /dev/null 2>&1 &&
        id=$(docker create "$image" 2>/dev/null) &&
        docker cp "$id:/liftoff-buildlog" "$dest" > /dev/null 2>&1
}

# ECR 호스트는 <계정>.dkr.ecr.<리전>.amazonaws.com이라 계정은 첫 점 앞이다.
registry_account() {
    printf '%s' "${1%%.*}"
}

