package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 맞는 앱이 없던 전달도 받은 것으로 남는다. 그 뒤에 앱을 등록하고 같은 전달을 다시 보내도 배포를 만들지 않는다.
func TestRedeliveryAfterAppRegistration(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	in := newApp("blog")
	push := store.Push{DeliveryID: "d-early", RepoKey: in.RepoKey, Branch: in.Branch, CommitSHA: "abc"}

	if got, err := st.CreateAutoDeployments(ctx, push); err != nil || len(got) != 0 {
		t.Fatalf("delivery before registration: %v, %v", got, err)
	}
	app, err := st.CreateApp(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAutoDeployments(ctx, push); !errors.Is(err, store.ErrDuplicateDelivery) {
		t.Fatalf("redelivery after registration: error = %v, want ErrDuplicateDelivery", err)
	}
	if list, err := st.ListDeployments(ctx, app.ID, 0, 50); err != nil || len(list) != 0 {
		t.Fatalf("deployments after redelivery = %+v, %v, want none", list, err)
	}

	// 새 전달 ID로 온 push는 배포를 만든다.
	push.DeliveryID = "d-later"
	if got, err := st.CreateAutoDeployments(ctx, push); err != nil || len(got) != 1 {
		t.Fatalf("new delivery after registration: %v, %v", got, err)
	}
}
