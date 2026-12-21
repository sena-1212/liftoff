package store_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func TestUserDeploymentPages(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	u, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	var all, failed, first []int64
	var firstID int64
	for _, name := range []string{"one", "two"} {
		a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: newApp(name), OwnerID: u.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}, "first", 2)
		if err != nil {
			t.Fatal(err)
		}
		ids := []int64{a.Last.ID}
		for i := 1; i < 20; i++ {
			status := store.StatusSucceeded
			if i%2 == 1 {
				status = store.StatusFailed
			}
			var id int64
			if err := st.Pool().QueryRow(ctx, `INSERT INTO deployments(app_id,kind,status,commit_sha) VALUES($1,'auto',$2,'abc') RETURNING id`, a.ID, status).Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			if status == store.StatusFailed {
				failed = append(failed, id)
			}
		}
		all = append(all, ids...)
		if name == "one" {
			firstID, first = a.ID, ids
		}
	}
	for _, tc := range []struct {
		filter store.UserDeploymentFilter
		want   []int64
	}{
		{store.UserDeploymentFilter{}, all},
		{store.UserDeploymentFilter{AppID: firstID}, first},
		{store.UserDeploymentFilter{Statuses: []store.Status{store.StatusFailed}}, failed},
	} {
		slices.Reverse(tc.want)
		var before int64
		for i := 0; i < len(tc.want); i += 20 {
			page, next, err := st.ListUserDeployments(ctx, u.ID, tc.filter, before, 20)
			if err != nil || len(page) != 20 {
				t.Fatal(len(page), err)
			}
			for j, d := range page {
				if d.ID != tc.want[i+j] || d.Serving {
					t.Fatalf("배포 %d = %+v, 기대 ID %d", i+j, d, tc.want[i+j])
				}
			}
			if i+20 == len(tc.want) {
				if next != nil {
					t.Fatal("마지막 페이지에 커서가 있음")
				}
			} else {
				if next == nil || *next != page[19].ID {
					t.Fatal("다음 페이지 커서 불일치")
				}
				before = *next
			}
		}
	}
}

func TestUserDeploymentServingAndDeletion(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	u, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: newApp("site"), OwnerID: u.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}, "first", 1)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, id int64) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, query, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE deployments SET status='succeeded',finished_at=now(),build_charge='charged',build_minutes=3,build_charged_at=now() WHERE id=$1`, a.Last.ID)
	exec(`UPDATE apps SET serving_deployment_id=(SELECT id FROM deployments WHERE app_id=$1) WHERE id=$1`, a.ID)
	exec(`INSERT INTO deployments(app_id,kind,status,commit_sha) VALUES($1,'auto','failed','second')`, a.ID)
	check := func(serving bool) {
		t.Helper()
		page, next, err := st.ListUserDeployments(ctx, u.ID, store.UserDeploymentFilter{}, 0, 20)
		if err != nil || next != nil || len(page) != 2 || page[0].Serving || page[1].Serving != serving {
			t.Fatal(page, next, err)
		}
		for i, item := range page {
			d, err := st.GetUserDeployment(ctx, u.ID, item.ID)
			if err != nil || d.Latest != (i == 0) || d.Serving != item.Serving || (d.ServingVersion != nil) != serving || serving && d.ServingVersion.CommitSHA != "first" {
				t.Fatal(d, err)
			}
		}
	}
	check(true)
	exec(`UPDATE apps SET proxy_mismatch=true WHERE id=$1`, a.ID)
	check(false)
	exec(`UPDATE apps SET proxy_mismatch=false,taken_down_at=now(),offline_at=now() WHERE id=$1`, a.ID)
	check(false)
	exec(`UPDATE apps SET deleted_at=now() WHERE id=$1`, a.ID)
	check(false)
	exec(`UPDATE apps SET delete_finished_at=now() WHERE id=$1`, a.ID)
	if page, next, err := st.ListUserDeployments(ctx, u.ID, store.UserDeploymentFilter{}, 0, 20); err != nil || len(page) != 0 || next != nil {
		t.Fatal(page, next, err)
	}
	if _, err := st.GetUserDeployment(ctx, u.ID, a.Last.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	apps, _, usage, err := st.AppOverview(ctx, u.ID, "", store.DefaultLimits())
	if err != nil || len(apps) != 0 || usage.UsedMinutes != 3 {
		t.Fatal(apps, usage, err)
	}
}
