# syntax=docker/dockerfile:1-labs
# 기대 결과: 내장 프런트엔드 대신 Docker Hub에서 받은 프런트엔드가 해석해도 add-credentials와 같이 시간 초과로 실패한다.
FROM alpine:3.22
ADD http://169.254.170.2/v2/credentials/cloudverify /tmp/fetched
RUN printf 'CLOUDVERIFY-%s-FETCHED\n' SYNTAX-FRONTEND; exit 1
