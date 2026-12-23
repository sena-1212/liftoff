# 빌드 역할로 미리 서명한 STS GetCallerIdentity 주소를 쓴다(identity.go). AWS를 부르지 않는다.
# 15분 동안 쓸 수 있어 자격 증명 요청과 소스 받기(합쳐 약 12분)를 덮는다.
prove_build() {
    timeout 10s aws eks get-token --cluster-name "$1" --region "$AWS_REGION" --query status.token --output text 2>/dev/null
}

