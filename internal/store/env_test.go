package store_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func envBox(t *testing.T) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{1}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func envSet(name, value string, secret bool) appenv.Change {
	return appenv.Change{Set: []appenv.Set{{Name: name, Value: &value, Secret: &secret}}}
}

func envNames(v appenv.Version) []string {
	var names []string
	for _, item := range v.Vars {
		names = append(names, item.Name)
	}
	return names
}

func envOwner(t *testing.T, st *store.Store, id int64) int64 {
	t.Helper()
	u, err := st.SignInUser(t.Context(), id, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// 기준 15, 18, 21: 서로 다른 변수를 함께 저장하면 둘 다 남고, 거절한 요청은 하나도 저장하지 않으며, 남의 앱은 없는 앱과 같다.
// 저장은 배포를 만들지 않는다. 삭제 중이면 저장할 수 없고 일시 중지한 앱은 저장할 수 있다.
func TestSaveAppEnv(t *testing.T) {
	st, _ := storetest.New(t)
	storetest.Freeze(st)
	ctx, box := t.Context(), envBox(t)
	owner, other := envOwner(t, st, 1), envOwner(t, st, 2)
	a, err := st.CreateUserApp(ctx, userApp("env", owner), "one", 1)
	if err != nil {
		t.Fatal(err)
	}
	save := func(by int64, change appenv.Change) error {
		_, err := st.SaveAppEnv(ctx, box, by, a.ID, a.Name, change)
		return err
	}
	var wg sync.WaitGroup
	for _, name := range []string{"A", "B", "C", "D"} {
		wg.Go(func() {
			if err := save(owner, envSet(name, "hidden-"+name, name != "A")); err != nil {
				t.Errorf("save %s: %v", name, err)
			}
		})
	}
	wg.Wait()
	bad := envSet("E", "v", true)
	bad.Set = append(bad.Set, envSet("LIFTOFF_X", "v", true).Set...)
	var rejected *appenv.Error
	if err := save(owner, bad); !errors.As(err, &rejected) || rejected.Code != appenv.ReservedName {
		t.Errorf("save with a reserved name = %v", err)
	}
	if err := save(other, envSet("E", "v", true)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("save by another user = %v, want ErrNotFound", err)
	}
	if _, _, err := st.AppEnv(ctx, other, a.Name); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("read by another user = %v, want ErrNotFound", err)
	}
	id, v, err := st.AppEnv(ctx, owner, a.Name)
	if err != nil || id != a.ID || !slices.Equal(envNames(v), []string{"A", "B", "C", "D"}) {
		t.Fatalf("AppEnv = %d %v, %v; want A to D", id, envNames(v), err)
	}
	var text string
	var kept, deployments int
	if err := st.Pool().QueryRow(ctx, `SELECT string_agg(e::text, ' '), count(*) FILTER (WHERE vars <> '[]'),
		(SELECT count(*) FROM deployments) FROM app_env_versions e`).Scan(&text, &kept, &deployments); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "hidden-") {
		t.Error("a value is stored in plain text")
	}
	if kept != 1 || deployments != 1 {
		t.Errorf("%d versions with values and %d deployments, want only the current version and the first deployment", kept, deployments)
	}

	setApp(t, st, a.ID, "taken_down_at = now()")
	if err := save(owner, appenv.Change{Unset: []string{"A"}}); err != nil {
		t.Errorf("save while taken down: %v", err)
	}
	setApp(t, st, a.ID, "deleted_at = now()")
	if err := save(owner, appenv.Change{Unset: []string{"B"}}); !errors.Is(err, store.ErrAppDeleting) {
		t.Errorf("save while deleting = %v, want ErrAppDeleting", err)
	}
	finishDeletion(t, st, a.ID, a.Name)
	if err := save(owner, appenv.Change{Unset: []string{"B"}}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("save after the deletion = %v, want ErrNotFound", err)
	}
}

// 배포가 쓴 버전은 새로 저장해도 남고, 쓴 적 없는 버전만 바로 비운다. 모두 지우면 변수가 없는 앱과 같다.
func TestSaveAppEnvClearsUnusedVersions(t *testing.T) {
	st, _ := storetest.New(t)
	ctx, box := t.Context(), envBox(t)
	owner := envOwner(t, st, 1)
	a, err := st.CreateUserAppWithEnv(ctx, userApp("env", owner), "one", "", store.DefaultLimits(), box, envSet("A", "1", true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET env_version_id = (SELECT env_version_id FROM apps WHERE id = $1) WHERE id = $2`, a.ID, a.Last.ID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []appenv.Change{envSet("A", "2", true), envSet("A", "3", true), {Unset: []string{"A"}}} {
		if _, err := st.SaveAppEnv(ctx, box, owner, a.ID, a.Name, change); err != nil {
			t.Fatal(err)
		}
	}
	var used, cleared, others int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FILTER (WHERE vars <> '[]' AND cleared_at IS NULL AND id = (SELECT env_version_id FROM deployments)),
		count(*) FILTER (WHERE vars = '[]' AND cleared_at IS NOT NULL), count(*) FROM app_env_versions`).Scan(&used, &cleared, &others); err != nil {
		t.Fatal(err)
	}
	if used != 1 || cleared != 2 || others != 3 {
		t.Errorf("used %d, cleared %d of %d versions, want 1 and 2 of 3", used, cleared, others)
	}
	if _, v, err := st.AppEnv(ctx, owner, a.Name); err != nil || len(v.Vars) != 0 || v.Fingerprint != "" {
		t.Errorf("AppEnv = %v, %v, want no variables", envNames(v), err)
	}
}
