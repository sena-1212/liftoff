# 기대 결과: 실패하고, 로그가 길어도 배포 실패 이유에 마지막에 찍은 문구가 남는다.
FROM alpine:3.22
RUN seq 1 1000; printf 'CLOUDVERIFY-%s-FAILURE\n' EXPECTED >&2; exit 1
