# 빌드 로그 스풀과 전송이다. build 단계(build.sh)와 post_build 단계(finish_logs.sh)가 함께 쓴다. 두 단계가 다른 셸에서
# 돌 수 있으므로 상태는 모두 로그 폴더($log_dir)의 파일에 둔다.
#   spool/<번호>: 가린 줄을 담는 1MiB 안팎의 세그먼트. 쓰는 쪽이 4개를 넘기면 가장 오래된 것을 지운다. 전송이 멈춰도
#     디스크 사용은 약 5MiB에서 멈추고, 보내기 전에 지운 세그먼트는 조각 번호를 건너뛰어 서버가 받지 못한 부분을 안다.
#   next: 다음 세그먼트 번호. stages: "<세그먼트 번호> <단계>" 줄. gap: 로그 가지가 멈춰 빠진 부분이 있다는 표시.
#   state: "<세그먼트> <위치> <다음 조각 번호> <보낸 단계> <보내는 중인 길이>". 보내다 멈췄으면 같은 번호·같은 내용으로
#     다시 보내고, 서버는 이미 받은 번호를 버린다.
# 한 줄이 조각 상한(256KiB)보다 길면 상한에서 끊는다. 끊은 자리에 걸친 값은 가리지 못한다(받아들인 한계).
log_chunk_bytes=262144

# log_writer는 명령 출력을 줄로 나눠 세그먼트에 덧붙인다. 첫 줄은 머리 줄 "==> $1"이다. \r도 줄 끝으로 다루고(\r\n은 한
# 줄 끝), ANSI 제어 문자를 지운 뒤 파일 $2의 값(긴 것부터 한 줄에 하나)을 가린다. 한 글자 RS는 다음 바이트를 기다리지
# 않아 \r로만 끝나는 진행 표시도 바로 나가고, 줄마다 fflush한다. RT는 gawk(CodeBuild 이미지의 awk)에만 있다.
# 명령마다 새 세그먼트에서 시작하므로 단계 경계가 세그먼트 경계다.
log_writer() {
    awk -v head="$1" -v secrets="$2" -v dir="$log_dir/spool" -v next_file="$log_dir/next" -v max="$log_chunk_bytes" '
        function open_segment() {
            if (out != "") close(out)
            out = sprintf("%s/%012d", dir, n++)
            size = 0
            printf "%d\n", n > next_file
            close(next_file)
            if (n > 4) system(sprintf("rm -f -- \047%s/%012d\047", dir, n - 5))
        }
        function emit(s) {
            if (size > 0 && size + length(s) >= 1048576) open_segment()
            print s > out
            fflush(out)
            size += length(s) + 1
        }
        function mask(s,    i, p, done) {
            for (i = 1; i <= nv; i++) {
                done = ""
                while ((p = index(s, vals[i])) > 0) {
                    done = done substr(s, 1, p - 1) "[redacted]"
                    s = substr(s, p + length(vals[i]))
                }
                s = done s
            }
            return s
        }
        BEGIN {
            RS = "[\r\n]"
            while ((getline v < secrets) > 0) if (v != "") vals[++nv] = v
            close(secrets)
            if ((getline n < next_file) <= 0) n = 0
            close(next_file)
            open_segment()
            emit("==> " head)
        }
        {
            if (cr && RT == "\n" && $0 == "") { cr = 0; next }
            cr = (RT == "\r")
            line = $0
            gsub(/\033\[[0-?]*[ -\/]*[@-~]/, "", line)
            gsub(/\033[\]PX^_][^\007\033]*(\007|\033\\|$)/, "", line)
            gsub(/\033[ -\/]*[0-~]?/, "", line)
            line = mask(line)
            while (length(line) >= max) { emit(substr(line, 1, max - 1)); line = substr(line, max) }
            emit(line)
        }'
}

# log_post는 조각 하나를 보낸다. 응답과 오류는 버린다. log_deadline(SECONDS)이 있으면 그때까지만 기다린다.
log_post() {
    local limit=10
    if [[ -n "${log_deadline:-}" ]]; then
        limit=$(( log_deadline - SECONDS < 10 ? log_deadline - SECONDS : 10 ))
        (( limit > 0 )) || return 0
    fi
    curl -s -o /dev/null --max-time "$limit" -X POST -H @"$log_dir/header" -H 'Content-Type: text/plain; charset=utf-8' \
        --data-binary @"$4" "$(< "$log_dir/url")?stage=$1&seq=$2&end=$3" 2>/dev/null || true
}

log_save() {
    printf '%s %s %s %s %s\n' "$seg" "$off" "$seq" "$sent_stage" "$1" > "$log_dir/state.new" && mv -f "$log_dir/state.new" "$log_dir/state"
}

# log_send는 쌓인 줄을 256KiB까지의 조각으로 보낸다. 쓰는 중일 수 있는 마지막 세그먼트는 마지막 줄바꿈까지만 보낸다.
# 보내지 못한 조각은 다시 보내지 않는다. 실패는 빌드에 영향을 주지 않는다.
log_send() {
    local seg off seq sent_stage pending newest file stage len lines n name
    read -r seg off seq sent_stage pending < "$log_dir/state" || return 0
    while :; do
        if (( pending == 0 )) && [[ -e "$log_dir/gap" ]]; then
            rm -f "$log_dir/gap"
            seq=$(( seq + 1 ))
            log_save 0
        fi
        newest=$(( $(cat "$log_dir/next" 2>/dev/null || echo 0) - 1 ))
        printf -v file '%s/spool/%012d' "$log_dir" "$seg"
        if [[ ! -e "$file" ]]; then
            (( seg < newest )) || return 0
            # 보내기 전에 쓰는 쪽이 지웠다. 남은 세그먼트로 넘어가며 번호를 하나 건너뛴다.
            seg=$(( 10#$(ls "$log_dir/spool" | head -n 1) )) off=0 pending=0 seq=$(( seq + 1 ))
            log_save 0
            continue
        fi
        stage=source
        while read -r n name; do
            (( n > seg )) || stage=$name
        done < <(cat "$log_dir/stages" 2>/dev/null)
        len=$pending
        if (( len == 0 )); then
            tail -c +"$((off + 1))" "$file" | head -c "$log_chunk_bytes" > "$log_dir/window"
            lines=$(tr -dc '\n' < "$log_dir/window" | wc -c)
            (( lines == 0 )) || len=$(head -n "$lines" "$log_dir/window" | wc -c)
        fi
        if (( len == 0 )); then
            (( seg < newest )) || return 0
            rm -f -- "$file"
            seg=$(( seg + 1 )) off=0
            log_save 0
            continue
        fi
        tail -c +"$((off + 1))" "$file" | head -c "$len" > "$log_dir/chunk"
        log_save "$len"
        log_post "$stage" "$seq" 0 "$log_dir/chunk"
        seq=$(( seq + 1 )) off=$(( off + len )) sent_stage=$stage pending=0
        log_save 0
    done
}
