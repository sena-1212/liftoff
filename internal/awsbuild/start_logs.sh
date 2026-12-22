# pre_build: 로그를 켠 빌드는 처리기 이미지를 받아 처리기(cmd/liftoff-buildlog)를 꺼내고 내용 해시를 확인한 뒤, 빌드마다
# 하나 뜨는 전송 프로세스(serve)를 띄운다. 이 단계는 빌드 사용량 구간 밖이다(buildTiming). 무엇이 실패해도 처리기 없이
# 빌드하고, 빌드 스크립트는 가리기 전 출력을 남기지 않는다. 이 단계가 실패하면 CodeBuild가 build 단계를 건너뛰므로 실패로
# 끝나지 않는다. 로그 폴더는 post_build(finish_logs.sh)가 지운다.
(
    set +e
    url="${LIFTOFF_LOG_URL:-}" image="${LIFTOFF_LOG_HELPER_IMAGE:-}" sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
    [[ -n "$url" && -n "$image" && -n "$sha" ]] || exit 0
    umask 077
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0

    # fetch_helper <이미지> <파일>: 이미지 안의 /liftoff-buildlog를 파일로 꺼낸다. 클라우드마다 다른 부분은 이 함수뿐이다.
    # AWS: CodeBuild 역할로 ECR에 로그인해 받는다. 로그인 정보는 로그 폴더 안에만 두고 바로 지운다.
    fetch_helper() {
        local image="$1" dest="$2" id status
        export DOCKER_CONFIG="$dir/docker"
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

    fetch_helper "$image" "$dir/helper.new" &&
        sum=$(sha256sum "$dir/helper.new") && [[ "${sum%% *}" == "$sha" ]] &&
        chmod 700 "$dir/helper.new" && mv -- "$dir/helper.new" "$dir/helper" || { rm -f -- "$dir/helper.new"; exit 0; }

    # 토큰은 표준 입력으로 넘겨 프로세스 목록에 보이지 않게 한다. 토큰이 없으면(서버가 로그를 시작하지 못함) 보내지 않고
    # 가릴 값과 개인 키 상태만 맡는다. 준비되지 않으면 소켓을 지워 빌드 스크립트가 쓰지 않게 한다. 전송 프로세스는 이
    # 단계의 출력을 쥐지 않는다(쥐면 CodeBuild가 단계 끝을 기다린다).
    # ECR 호스트는 <계정>.dkr.ecr.<리전>.amazonaws.com이라 계정은 첫 점 앞이다.
    registry=${LIFTOFF_REGISTRY_HOST:-}
    exec {ready}< <(exec "$dir/helper" serve --socket "$dir/s" --url "$url" --registry "$registry" --registry-account "${registry%%.*}" \
        2>/dev/null <<< "${LIFTOFF_LOG_TOKEN:-}")
    read -r -t 5 -u "$ready" line
    exec {ready}<&-
    [[ "$line" == ready ]] || rm -f -- "$dir/s"
) || true
