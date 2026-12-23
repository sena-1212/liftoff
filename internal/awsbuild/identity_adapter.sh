# 빌드 역할로 미리 서명한 STS GetCallerIdentity 주소다. 서버가 STS에 보내 어느 빌드인지 확인한다(identity.go). 서명만 하고 AWS를
# 부르지 않으며, EKS 권한도 필요 없다. 15분 동안 쓸 수 있어 자격 증명 요청과 소스 받기(합쳐 약 12분)를 덮는다. 자격 증명 주소가
# 답하지 않아도 10초 안에 끝난다.
prove_build() {
    timeout 10s aws eks get-token --cluster-name "$1" --region "$AWS_REGION" --query status.token --output text 2>/dev/null
}

