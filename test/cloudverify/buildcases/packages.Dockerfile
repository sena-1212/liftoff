# 기대 결과: 성공한다. RUN에서 DNS와 패키지 내려받기가 된다.
FROM node:24-alpine
WORKDIR /app
RUN nslookup registry.npmjs.org
RUN apk add --no-cache tree && tree --version
RUN npm install --no-audit --no-fund is-number@7.0.0 && node -e 'require("is-number")'
RUN printf 'CLOUDVERIFY-%s-OK\n' PACKAGES
