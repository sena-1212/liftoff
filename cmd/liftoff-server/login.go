package main

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

// loginConfig는 화면에서 하는 로그인, GitHub 연결, 사용자 관리의 설정이다. 앱 수 상한과 이전 웹훅 시크릿은 생략할 수 있다.
type loginConfig struct {
	app                   github.App
	webhookSecret         string
	previousWebhookSecret string
	limits                store.LimitDefaults
	webURL                string
	github                github.Login
	secrets               *secretbox.Box
	adminGitHubIDs        []int64
}

// readLoginConfig는 로그인 설정을 읽는다. 오류에는 변수 이름만 넣고 값은 넣지 않는다.
func readLoginConfig(getenv func(string) string) (loginConfig, error) {
	var (
		c   loginConfig
		err error
	)
	if c.webURL, err = webURL(getenv); err != nil {
		return loginConfig{}, err
	}
	if c.github.ClientID, err = requiredToken(getenv, "LIFTOFF_GITHUB_CLIENT_ID"); err != nil {
		return loginConfig{}, err
	}
	if c.github.ClientSecret, err = requiredToken(getenv, "LIFTOFF_GITHUB_CLIENT_SECRET"); err != nil {
		return loginConfig{}, err
	}
	if c.github.AppSlug, err = appSlug(getenv); err != nil {
		return loginConfig{}, err
	}
	if c.secrets, err = encryptionKey(getenv); err != nil {
		return loginConfig{}, err
	}
	if c.adminGitHubIDs, err = adminGitHubIDs(getenv); err != nil {
		return loginConfig{}, err
	}
	c.app.Login = c.github
	if c.app.PrivateKey, err = appPrivateKey(getenv); err != nil {
		return loginConfig{}, err
	}
	if c.webhookSecret, err = requiredToken(getenv, "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET"); err != nil {
		return loginConfig{}, err
	}
	if c.previousWebhookSecret, err = optionalToken(getenv, "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS"); err != nil {
		return loginConfig{}, err
	}
	c.limits = store.DefaultLimits()
	for _, setting := range []struct {
		name   string
		target *int
	}{
		{"LIFTOFF_USER_APP_LIMIT", &c.limits.AppLimit},
		{"LIFTOFF_USER_BUILD_CONCURRENCY", &c.limits.BuildConcurrency},
		{"LIFTOFF_USER_BUILD_MINUTES", &c.limits.MonthlyBuildMinutes},
	} {
		if v := getenv(setting.name); v != "" {
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 1 {
				return loginConfig{}, errors.New(setting.name + " must be a positive integer")
			}
			*setting.target = int(n)
		}
	}
	return c, nil
}

// appSlug는 GitHub App 주소(github.com/apps/<이름>)의 이름(LIFTOFF_GITHUB_APP_SLUG)을 읽는다.
func appSlug(getenv func(string) string) (string, error) {
	v := getenv("LIFTOFF_GITHUB_APP_SLUG")
	if v == "" {
		return "", errors.New("LIFTOFF_GITHUB_APP_SLUG is required")
	}
	if !dnsLabel.MatchString(v) { // GitHub도 소문자, 숫자, -만 쓴다
		return "", errors.New("LIFTOFF_GITHUB_APP_SLUG must be the name in the GitHub App URL (github.com/apps/<name>)")
	}
	return v, nil
}

// encryptionKey는 DB에 저장할 비밀값의 암호화 키(LIFTOFF_ENCRYPTION_KEY, base64로 쓴 32바이트)를 읽는다.
func encryptionKey(getenv func(string) string) (*secretbox.Box, error) {
	v, err := requiredToken(getenv, "LIFTOFF_ENCRYPTION_KEY")
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(key) != secretbox.KeySize {
		return nil, errors.New("LIFTOFF_ENCRYPTION_KEY must be 32 bytes encoded in base64")
	}
	return secretbox.New(key)
}

// webURL은 화면의 주소(LIFTOFF_WEB_URL)를 읽는다. 브라우저가 보내는 Origin과 글자 그대로 비교하므로,
// 브라우저가 쓰는 표기(소문자 호스트, 기본 포트 생략, 끝의 / 없음)만 받는다.
func webURL(getenv func(string) string) (string, error) {
	v := getenv("LIFTOFF_WEB_URL")
	if v == "" {
		return "", errors.New("LIFTOFF_WEB_URL is required")
	}
	if !validOrigin(v) {
		return "", errors.New("LIFTOFF_WEB_URL must be https://<host>[:port] or http://localhost[:port], in lowercase and without a path or the default port")
	}
	return v, nil
}

func validOrigin(v string) bool {
	u, err := url.Parse(v)
	if err != nil || v != u.Scheme+"://"+u.Host {
		return false
	}
	host := u.Hostname()
	switch u.Scheme {
	case "https":
		for _, label := range strings.Split(host, ".") {
			if !dnsLabel.MatchString(label) {
				return false
			}
		}
	case "http":
		if host != "localhost" {
			return false
		}
	default:
		return false
	}
	if u.Host == host {
		return true
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port > 0 && u.Port() == strconv.FormatUint(port, 10) &&
		u.Port() != map[string]string{"https": "443", "http": "80"}[u.Scheme]
}

// adminGitHubIDs는 관리자의 GitHub 숫자 ID 목록(LIFTOFF_ADMIN_GITHUB_IDS, 쉼표로 나눔)을 읽는다.
func adminGitHubIDs(getenv func(string) string) ([]int64, error) {
	v := getenv("LIFTOFF_ADMIN_GITHUB_IDS")
	if v == "" {
		return nil, errors.New("LIFTOFF_ADMIN_GITHUB_IDS is required")
	}
	var ids []int64
	for _, field := range strings.Split(v, ",") {
		id, err := strconv.ParseUint(strings.TrimSpace(field), 10, 63)
		if err != nil || id == 0 {
			return nil, errors.New("LIFTOFF_ADMIN_GITHUB_IDS must be numeric GitHub user IDs separated by commas")
		}
		ids = append(ids, int64(id))
	}
	return ids, nil
}

func appPrivateKey(getenv func(string) string) (*rsa.PrivateKey, error) {
	const name = "LIFTOFF_GITHUB_APP_PRIVATE_KEY"
	v, err := requiredToken(getenv, name)
	if err != nil {
		return nil, err
	}
	invalid := errors.New(name + " must be a base64-encoded RSA private key in PEM format")
	data, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return nil, invalid
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, invalid
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	raw, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := raw.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, invalid
	}
	return key, nil
}
