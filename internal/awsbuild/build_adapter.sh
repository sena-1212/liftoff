# AWS CodeBuild의 build 단계 어댑터다. 함수의 약속은 internal/buildscript의 Build에 있다.
secret_store_name=SSM
registry_name=ECR
registry_user=AWS

read_hub_token() {
    aws ssm get-parameter --name "$LIFTOFF_DOCKERHUB_TOKEN_PARAMETER" --with-decryption \
        --query Parameter.Value --output text 2>/dev/null
}

read_registry_password() {
    aws ecr get-login-password --region "$AWS_REGION" 2>/dev/null
}

# 빌드 역할로 미리 서명한 STS GetCallerIdentity 주소다. 서버가 STS에 보내 어느 빌드인지 확인한다(identity.go). 서명만 하고 AWS를
# 부르지 않으며, EKS 권한도 필요 없다. 15분 동안 쓸 수 있어 자격 증명 요청과 소스 받기(합쳐 약 12분)를 덮는다.
prove_build() {
    aws eks get-token --cluster-name "$1" --region "$AWS_REGION" --query status.token --output text 2>/dev/null
}

# CodeBuild 빌더의 자격 증명은 169.254.170.2에서 온다. 인스턴스 메타데이터(169.254.169.254)는 빌더 셸에도 필요 없어
# 빌드 내내 막는다.
block_build_credentials() {
    iptables -w 5 -I DOCKER-USER -d 169.254.170.2 -j DROP &&
        iptables -w 5 -I OUTPUT -d 169.254.169.254 -j DROP
}

# Git과 BuildKit의 원격 소스 요청도 자격 증명 주소에 닿지 않게 한다.
credential_access() {
    if ! iptables -w 5 "$1" OUTPUT -d 169.254.170.2 -j DROP; then
        fail "could not change CodeBuild credential access"
        return 1
    fi
}

