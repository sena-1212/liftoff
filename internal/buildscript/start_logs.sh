# 클라우드별 어댑터(buildscript.StartLogs)가 정한 fetch_helper·registry_account를 쓴다.
# pre_build: 로그를 켠 빌드는 처리기 이미지를 받아 처리기(cmd/liftoff-buildlog)를 꺼내고 내용 해시를 확인한 뒤, 빌드마다
# 하나 뜨는 전송 프로세스(serve)를 띄운다. 이 단계는 빌드 사용량 구간 밖이다(buildTiming). 무엇이 실패해도 처리기 없이
# 빌드하고, 빌드 스크립트는 가리기 전 출력을 남기지 않는다. 이 단계가 실패하면 빌드 서비스가 build 단계를 건너뛰므로 실패로
# 끝나지 않는다. 로그 폴더는 post_build(finish_logs.sh)가 지운다.
(
    set +e
    url="${LIFTOFF_LOG_URL:-}" image="${LIFTOFF_LOG_HELPER_IMAGE:-}" sha="${LIFTOFF_LOG_HELPER_SHA256:-}"
    [[ -n "$url" && -n "$image" && -n "$sha" ]] || exit 0
    umask 077
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0

    fetch_helper "$image" "$dir/helper.new" &&
        sum=$(sha256sum "$dir/helper.new") && [[ "${sum%% *}" == "$sha" ]] &&
        chmod 700 "$dir/helper.new" && mv -- "$dir/helper.new" "$dir/helper" || { rm -f -- "$dir/helper.new"; exit 0; }

    # 토큰은 표준 입력으로 넘겨 프로세스 목록에 보이지 않게 한다. 토큰이 없으면(서버가 로그를 시작하지 못함) 보내지 않고
    # 가릴 값과 개인 키 상태만 맡는다. 준비되지 않으면 소켓을 지워 빌드 스크립트가 쓰지 않게 한다. 전송 프로세스는 이
    # 단계의 출력을 쥐지 않는다(쥐면 빌드 서비스가 단계 끝을 기다린다).
    registry=${LIFTOFF_REGISTRY_HOST:-}
    account=$(registry_account "$registry")
    exec {ready}< <(exec "$dir/helper" serve --socket "$dir/s" --url "$url" --registry "$registry" --registry-account "$account" \
        2>/dev/null <<< "${LIFTOFF_LOG_TOKEN:-}")
    read -r -t 5 -u "$ready" line
    exec {ready}<&-
    [[ "$line" == ready ]] || rm -f -- "$dir/s"
) || true
