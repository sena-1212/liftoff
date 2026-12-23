package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireAPIToken은 운영 토큰이 맞을 때만 h를 부른다. 토큰은 해시로 바꿔 상수 시간으로 비교한다.
// 설정한 토큰이 비어 있으면 모든 요청을 거부한다.
func (s *Server) requireAPIToken(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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

// hashOperatorToken은 운영 토큰의 SHA-256이다. 비어 있으면 nil이다.
func hashOperatorToken(token string) []byte {
	if token == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
