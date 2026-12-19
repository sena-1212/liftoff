//go:build liftoff_test

package dockerrt

import (
	"encoding/json"
	"os"
)

// e2e 프로세스가 종료되면 Ryuk이 같은 세션의 자원만 지운다.
func resourceLabels(labels map[string]string) map[string]string {
	if raw := os.Getenv("LIFTOFF_TEST_DOCKER_LABELS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &labels); err != nil {
			panic(err)
		}
	}
	return labels
}
