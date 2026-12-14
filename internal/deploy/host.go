package deploy

// AppHost는 앱의 공개 호스트 이름을 만든다. 도메인이 비어 있으면 localhost를 쓴다.
func AppHost(app, domain string) string {
	if domain == "" {
		domain = "localhost"
	}
	return app + "." + domain
}
