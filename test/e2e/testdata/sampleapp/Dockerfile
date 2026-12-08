# 바이너리는 저장소에 없다. 시험(writeSampleApp)이 실행 중에 sampleapp을 정적으로 빌드해 임시 빌드 컨텍스트에 이 Dockerfile과 함께 넣는다.
FROM scratch
ARG LIFTOFF_COMMIT_SHA=unknown
ARG LIFTOFF_DEPLOYMENT_ID=unknown
ENV LIFTOFF_COMMIT_SHA=$LIFTOFF_COMMIT_SHA
ENV LIFTOFF_DEPLOYMENT_ID=$LIFTOFF_DEPLOYMENT_ID
COPY sampleapp /sampleapp
COPY app.json /app.json
ENTRYPOINT ["/sampleapp"]
