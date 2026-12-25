package store_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// DB가 받는 배포 종류는 모두 성질이 적혀 있고, SQL의 목록은 그 성질과 같다. 새 종류를 더하며 성질을 빠뜨리면 여기서 드러난다.
func TestEveryKindHasTraits(t *testing.T) {
	st, _ := storetest.New(t)
	var check string
	if err := st.Pool().QueryRow(t.Context(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conname = 'deployments_kind_check'`).Scan(&check); err != nil {
		t.Fatal(err)
	}
	all, image, superseded, sourceEnv := store.KindLists()
	for _, c := range []struct {
		name      string
		got, want []string
	}{
		{"kinds the database accepts", quoted(check), all},
		{"kinds that reuse an image", quoted(store.SQLImageKinds), image},
		{"kinds superseded by a push", quoted(store.SQLSupersededKinds), superseded},
		{"kinds that use the variables of their source", quoted(store.SQLSourceEnvKinds), sourceEnv},
	} {
		slices.Sort(c.got)
		slices.Sort(c.want)
		if len(c.got) == 0 || !slices.Equal(c.got, c.want) {
			t.Errorf("%s: SQL has %v, the traits say %v", c.name, c.got, c.want)
		}
	}
}

func quoted(sql string) []string {
	var values []string
	for _, m := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(sql, -1) {
		values = append(values, m[1])
	}
	return values
}

// 시작 전에 할 일은 종류마다 정해져 있다. 재개만 확인 없이 시작하고, push와 최신 배포만 시작할 때 최신 커밋을 고른다(docs/design.md).
func TestKindsBeforeStart(t *testing.T) {
	for kind, want := range map[store.Kind]struct{ accessCheck, branchHead bool }{
		store.KindAuto:         {true, true},
		store.KindDeployLatest: {true, true},
		store.KindRedeploy:     {true, false},
		store.KindRollback:     {true, false},
		store.KindRestore:      {false, false},
		store.KindEnvChange:    {true, false}, // 서비스 중인 버전이 없을 때만 최신 커밋을 고른다
		"unknown":              {true, false}, // 새 서버가 만든 종류여도 확인을 건너뛰지 않는다
	} {
		if kind.NeedsAccessCheck() != want.accessCheck || kind.UsesBranchHead() != want.branchHead {
			t.Errorf("%s: access check %t, branch head %t, want %+v", kind, kind.NeedsAccessCheck(), kind.UsesBranchHead(), want)
		}
	}
}
