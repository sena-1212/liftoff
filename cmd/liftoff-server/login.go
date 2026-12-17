package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/sena-1212/liftoff/internal/github"
)

// loginConfig는 화면에서 하는 로그인과 사용자 관리의 설정이다. 모두 필수다.
type loginConfig struct {
	webURL         string
	github         github.Login
	adminGitHubIDs []int64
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
	if c.adminGitHubIDs, err = adminGitHubIDs(getenv); err != nil {
		return loginConfig{}, err
	}
	return c, nil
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
