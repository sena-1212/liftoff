# 기대 결과: 1시간 동안 끝나지 않아 docker build 제한 시간(기본 20분)에 걸린다. 30초마다 로그를 남긴다.
FROM alpine:3.22
RUN for i in $(seq 1 120); do echo "waiting $i/120"; sleep 30; done; printf 'CLOUDVERIFY-%s-NOT-ENFORCED\n' TIMEOUT; exit 1
