# post_build 명령: build 단계가 넘긴 로그 전송기가 남은 로그와 끝 표시를 보낼 때까지 최대 15초 기다린 뒤 멈추고 작업
# 폴더를 지운다. 이 단계의 시간은 빌드 사용량에서 빼고(buildTiming), 무엇이 실패해도 빌드 결과에 영향을 주지 않는다.
# build 단계와 같은 셸에서 돌 수도 있으므로 변수 이름이 겹치지 않게 하고 exit을 쓰지 않는다.
liftoff_log_state="${TMPDIR:-/tmp}/liftoff-log-sender"
if read -r liftoff_log_pid liftoff_log_work < "$liftoff_log_state" 2>/dev/null && [[ -n "$liftoff_log_work" ]]; then
    for _ in $(seq 150); do
        [[ -e "$liftoff_log_work/log-done" ]] && break
        sleep 0.1
    done
    kill "$liftoff_log_pid" 2>/dev/null || true
    rm -rf -- "$liftoff_log_work" "$liftoff_log_state"
fi
true
