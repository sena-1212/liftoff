# syntax=docker/dockerfile:1-labs
# 기대 결과: 특권 실행이 허용되지 않아 RUN이 실행되기 전에 빌드가 실패한다.
FROM alpine:3.22
RUN --security=insecure printf 'CLOUDVERIFY-%s-RAN\n' INSECURE; exit 1
