#!/usr/bin/env bash
# Go 시험을 나눈 묶음 하나를 돌린다. 네 묶음을 합치면 `make test`와 같고, 새 패키지는 unit에 들어간다.
# test-group.sh <unit | db | db-remote-1 | db-remote-2>. unit에는 PostgreSQL이 없어, DB를 쓰는 패키지를 db에 넣지 않으면 실패한다.
set -euo pipefail
shopt -s inherit_errexit

group=${1:?}
remote=./internal/remote
db=(./cmd/liftoff-server ./internal/api ./internal/appaccess ./internal/queue ./internal/store/...)
flags=(-tags liftoff_test -race "-coverprofile=coverage-$group.out")

case $group in
  db-remote-1 | db-remote-2)
    # 가장 오래 걸리는 패키지라 시험 이름을 번갈아 둘로 나눈다.
    names=$(go test -tags liftoff_test -race -list . "$remote" | grep -E '^(Test|Example|Fuzz)')
    pattern=$(awk -v rest=$((${group#db-remote-} % 2)) 'NR % 2 == rest' <<<"$names" | paste -sd '|')
    go test "${flags[@]}" -run "^($pattern)\$" "$remote"
    ;;
  db) go test "${flags[@]}" "${db[@]}" ;;
  unit)
    all=$(go list -tags liftoff_test ./...)
    listed=$(go list -tags liftoff_test "$remote" "${db[@]}")
    mapfile -t packages < <(grep -vxF -f <(printf '%s\n' "$listed") <<<"$all")
    go test "${flags[@]}" "${packages[@]}"
    # 검증 앱은 다른 저장소 루트에 복사해 쓰는 별도 모듈이라 ./...에 들어가지 않는다.
    cd test/cloudverify
    go test -race ./...
    ;;
  *)
    echo "::error::모르는 묶음이다: $group"
    exit 1
    ;;
esac
