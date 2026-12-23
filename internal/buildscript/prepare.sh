# pre_build: 처리기 이미지를 받아 <폴더>/helper에 두고, 처리기에 든 start 스크립트를 실행한다. 어댑터 뒤에 붙는다.
# 이 단계가 실패하면 빌드 서비스가 build 단계를 건너뛰므로, 까닭만 failure에 남기고 build 단계가 실패로 끝낸다.
(
    set +e
    umask 077
    dir=$(mktemp -d) && printf '%s\n' "$dir" > "${TMPDIR:-/tmp}/liftoff-build-log" || exit 0
    deadline=$((SECONDS + 120))
    for delay in 2 4 8 16 ""; do
        limit=$((deadline - SECONDS))
        # timeout은 0초를 제한 없음으로 본다.
        (( limit > 0 )) || break
        (( limit <= 60 )) || limit=60
        # 로그인 정보를 포함한 임시 파일은 fetch 폴더에만 생긴다.
        rm -rf -- "$dir/fetch"
        mkdir -- "$dir/fetch"
        # timeout이 docker pull 등 프로세스 그룹 전체를 끝내게, 셸 함수의 정의를 새 bash에 넘긴다.
        timeout --kill-after=5s "${limit}s" bash -c "$(declare -f)"$'\n''fetch_helper "$@"' \
            fetch_helper "${LIFTOFF_LOG_HELPER_IMAGE:-}" "$dir/fetch/helper"
        case $? in
        0) failure="" ;;
        124 | 137) failure=fetch_timeout ;;
        *) failure=fetch_failed ;;
        esac
        [[ -n "$failure" && -n "$delay" ]] && (( SECONDS + delay < deadline )) || break
        sleep "$delay"
    done
    script=""
    if [[ -z "$failure" ]]; then
        chmod 700 "$dir/fetch/helper" && mv -- "$dir/fetch/helper" "$dir/helper" &&
            script=$("$dir/helper" script start 2>/dev/null)
        [[ -n "$script" ]] || failure=prepare_failed
    fi
    rm -rf -- "$dir/fetch"
    [[ -z "$failure" ]] || { rm -f -- "$dir/helper"; printf '%s\n' "$failure" > "$dir/failure"; exit 0; }
    eval "$script"
) || true
