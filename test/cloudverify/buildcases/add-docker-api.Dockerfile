# 기대 결과: BuildKit이 바깥 컨테이너의 Docker API에 연결하지 못하고 시간 초과로 실패한다.
FROM alpine:3.22
ADD http://127.0.0.1:2375/version /tmp/fetched
RUN printf 'CLOUDVERIFY-%s-FETCHED\n' DOCKER-API; exit 1
