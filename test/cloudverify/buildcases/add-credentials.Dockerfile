# 기대 결과: BuildKit이 자격 증명 주소에 연결하지 못하고 시간 초과로 실패한다.
# 받아 왔다면 그 파일이 든 이미지를 게시하지 않게 RUN에서 실패시킨다. 받은 내용은 출력하지 않는다.
FROM alpine:3.22
ADD http://169.254.170.2/v2/credentials/cloudverify /tmp/fetched
RUN printf 'CLOUDVERIFY-%s-FETCHED\n' CREDENTIALS; exit 1
