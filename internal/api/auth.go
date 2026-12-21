package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireAPIToken은 토큰 API 경로의 핸들러 h를 운영 토큰 검사로 감싼다. 토큰이 맞을 때만 h를 부르므로,
// 경로 값·쿼리·본문 검사와 앱 조회는 인증을 통과한 요청에만 일어난다.
//
// 토큰은 SHA-256으로 바꾼 뒤 상수 시간으로 비교한다. 해시는 길이가 같아 토큰 길이와 상관없이 비교 시간이 같다.
// 설정한 토큰이 비어 있으면(operatorTokenHash가 없으면) 모든 요청을 거부한다.
func (s *Server) requireAPIToken(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Bearer 접두는 에이전트 API(machineID)와 같은 방식으로 뗀다.
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || len(s.operatorTokenHash) != sha256.Size {
			rejectOperator(w)
			return
		}
		got := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(got[:], s.operatorTokenHash) != 1 {
			rejectOperator(w)
			return
		}
		h(w, r)
	}
}

func rejectOperator(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "invalid_operator_token", "operator token is missing or invalid")
}

// hashOperatorToken은 운영 토큰의 SHA-256 값이다. 토큰이 비어 있으면 nil이라 모든 요청을 거부한다.
func hashOperatorToken(token string) []byte {
	if token == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
