// Package gitref는 Git 커밋과 ref를 다룬다.
package gitref

// IsCommitSHA는 s가 git 커밋 ID(SHA-1은 40자, SHA-256은 64자의 소문자 16진수)인지 본다.
// 모두 0인 값은 "커밋 없음"을 뜻하므로 커밋 ID가 아니다.
func IsCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	nonZero := false
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
		nonZero = nonZero || c != '0'
	}
	return nonZero
}
