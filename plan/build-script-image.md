# build-script-image

## 결정·메모
- 다이제스트는 서버 이미지에 파일이 아니라 환경 변수(`LIFTOFF_BUILD_LOG_HELPER_DIGEST`)로 넣는다 — 이미지 밖에서 실행할 때도 같은 이름으로 넘길 수 있다 — 틀렸을 때 비용: `Dockerfile`과 서버 설정 읽기 한 곳만 바꾼다.
- `main-ci`는 처리기를 별도 job(`helper`)에서 먼저 만든다 — `trivy-action`을 한 job에서 두 번 부르면 앞의 `input`이 남아 뒤 이미지를 검사하지 않는다 — 틀렸을 때 비용: 서버·에이전트 이미지 빌드가 처리기를 기다리는 1~2분.
- 게시 전에 서버 이미지에 든 다이제스트와 처리기 파일을 비교한다 — 처리기 저장소는 태그를 바꾸거나 지우기 어려워 잘못 올린 뒤 실패하면 남는다 — 틀렸을 때 비용: 없음.
- 처리기 이미지는 OCI 폴더로 남긴다 — Trivy가 OCI tar를 읽지 못한다 — 틀렸을 때 비용: 내보내기 옵션만 바꾼다.
- 경고 이름을 `build ran without log helper`에서 `build helper failed`로 바꿨다 — 이제 처리기 없이 빌드하지 않는다 — 틀렸을 때 비용: 옛 이름으로 찾는 로그 검색이 있으면 고쳐야 한다.

완료 기준 확인(2026-12-23):
- 1~7: `go test -tags liftoff_test`로 `internal/awsbuild`, `internal/logship`, `cmd/liftoff-buildlog`, `cmd/liftoff-server` 통과. 120초 제한은 줄이지 않고 실제 시간으로 확인했다.
- 1·4: 새 `pre_build` 스크립트를 실제 Docker와 로컬 레지스트리로 돌려 다이제스트로 받은 처리기가 스크립트를 내주고, 끝난 뒤 폴더와 컨테이너가 남지 않는 것을 봤다.
- 8: 로컬 레지스트리에서 `publish-helper.sh`를 네 경우로 돌렸다. 다이제스트가 다르거나 없으면 올리지 않고 실패, 같으면 게시, 다시 돌리면 같은 다이제스트로 성공.
- 9: 캐시 없이 두 번 만든 이미지의 다이제스트가 같다(`sha256:78b346be…`).
- 전체: `make test`와 같은 명령(`-race`, 전체 패키지) 통과, `make lint` 0건, `bash scripts/check.sh` 통과.
- 남은 것: 머지 뒤 `main-ci` 게시 결과, 출시 전 운영 서버의 처리기 저장소 설정, 출시 뒤 실제 CodeBuild 배포.
