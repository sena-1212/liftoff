package deploy

// AppHost는 앱의 공개 호스트 이름이다. domain이 비어 있으면 localhost를 쓴다.
func AppHost(app, domain string) string {
	if domain == "" {
		domain = "localhost"
	}
	return app + "." + domain
}
