package store_test

import (
	"context"
	"testing"

	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 등록한 주소와 정규화한 키는 서로 다른 열에 그대로 저장된다.
func TestCreateAppStoresRepoURLAndKey(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	in := newApp("blog")
	if _, err := st.CreateApp(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := st.AppByName(ctx, "blog")
	if err != nil {
		t.Fatal(err)
	}
	if got.RepoURL != in.RepoURL || got.RepoKey != in.RepoKey || got.RepoURL == got.RepoKey {
		t.Fatalf("stored url %q, key %q, want url %q, key %q", got.RepoURL, got.RepoKey, in.RepoURL, in.RepoKey)
	}
}
