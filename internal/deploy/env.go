package deploy

// EnvVar는 앱에 주는 환경 변수 하나다. Secret이면 빌드에서 비밀값으로 준다.
type EnvVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret,omitempty"`
}

// String과 GoString은 이름만 낸다. 값이 로그나 오류 문구에 섞이지 않게 한다.
func (v EnvVar) String() string { return v.Name }

func (v EnvVar) GoString() string { return v.Name }
