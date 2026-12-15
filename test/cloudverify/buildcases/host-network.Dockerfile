# 기대 결과: 호스트 네트워크가 허용되지 않아 RUN이 실행되기 전에 빌드가 실패한다.
# 문구는 printf로 조립한다. 오류에 함께 나오는 Dockerfile 원문과 실제 출력을 구별하기 위해서다(다른 사례도 같다).
FROM alpine:3.22
RUN --network=host printf 'CLOUDVERIFY-%s-RAN\n' HOST-NETWORK; exit 1
