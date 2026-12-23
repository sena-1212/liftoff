package awsbuild

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	et "github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

func TestPruneECR(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := "liftoff-apps/42-7--app"
		prefix := testRegistry.host + "/" + repo + "@"
		digest := func(i int) string { return fmt.Sprintf("sha256:%064x", i) }
		ref := func(i int) string { return prefix + digest(i) }
		entries := map[string]et.ImageDetail{}
		for i := 1; i <= 105; i++ {
			pushed := time.Now().Add(-2 * time.Hour)
			if i <= 3 {
				pushed = time.Now().Add(-time.Hour)
			}
			entries[digest(i)] = et.ImageDetail{ImageDigest: aws.String(digest(i)), ImagePushedAt: &pushed}
		}
		keep := []string{ref(2), ref(4), digest(5), testRegistry.host + "/liftoff-apps/43-other@" + digest(6)}
		retired := []string{ref(1), ref(2), digest(3), testRegistry.host + "/liftoff-apps/43-other@" + digest(3), ref(106)}
		var attempts int
		var lastPage bool
		images := fakeImages{
			list: func(in *ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
				if aws.ToString(in.RepositoryName) != repo || aws.ToString(in.RegistryId) != testRegistry.account {
					t.Fatalf("wrong ECR repository: %+v", in)
				}
				page := aws.ToString(in.NextToken)
				out := &ecr.DescribeImagesOutput{}
				if page == "" {
					lastPage = false
					out.NextToken = aws.String("next")
				} else {
					lastPage = true
				}
				for key, image := range entries {
					if (key <= digest(50)) == (page == "") {
						out.ImageDetails = append(out.ImageDetails, image)
					}
				}
				return out, nil
			},
			delete: func(in *ecr.BatchDeleteImageInput) (*ecr.BatchDeleteImageOutput, error) {
				if !lastPage {
					t.Fatal("deleted images before listing the final page")
				}
				if len(in.ImageIds) > 100 { // BatchDeleteImage의 요청 상한
					t.Errorf("BatchDeleteImage was sent %d images, the limit is 100", len(in.ImageIds))
				}
				out := &ecr.BatchDeleteImageOutput{}
				for _, id := range in.ImageIds {
					key := aws.ToString(id.ImageDigest)
					if _, present := entries[key]; !present {
						t.Fatalf("deletion requested for digest absent from listing: %s", key)
					}
					switch {
					case key == digest(2) || key == digest(3) || key == digest(4):
						t.Fatalf("protected digest deleted: %s", key)
					case key == digest(6) && attempts == 0:
						out.Failures = append(out.Failures, et.ImageFailure{
							ImageId: &id, FailureCode: et.ImageFailureCodeKmsError, FailureReason: aws.String("temporary"),
						})
					case key == digest(7):
						delete(entries, key)
						out.Failures = append(out.Failures, et.ImageFailure{ImageId: &id, FailureCode: et.ImageFailureCodeImageNotFound})
					default:
						delete(entries, key)
						out.ImageIds = append(out.ImageIds, id)
					}
				}
				return out, nil
			},
		}
		b := testBuilder(nil, images)
		removed, err := b.Prune(t.Context(), 42, "7--app", keep, retired)
		if err == nil || !strings.Contains(err.Error(), digest(6)+": KmsError: temporary") ||
			len(removed) != 101 ||
			!slices.Contains(removed, ref(1)) || !slices.Contains(removed, ref(7)) {
			t.Fatalf("first prune = %d images, %v", len(removed), err)
		}
		attempts++
		removed, err = b.Prune(t.Context(), 42, "7--app", keep, retired)
		if err != nil || !slices.Equal(removed, []string{ref(6)}) || len(entries) != 3 {
			t.Fatalf("second prune = %v, %v; %d images left", removed, err, len(entries))
		}
	})
}

// 앱마다 접두어 아래의 ID와 이름으로 된 저장소를 쓰고, 그런 저장소를 만들 수 없는 레지스트리 주소는 시작할 때 거절한다.
func TestECRRepositoryNames(t *testing.T) {
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
	newBuilder := func(registry string) (*Builder, error) {
		return New(t.Context(), "ap-southeast-2", "liftoff", registry, testHelperImage, DefaultBuildTimeout, slog.New(slog.DiscardHandler))
	}
	b, err := newBuilder(testRegistry.host + "/liftoff_apps/prod")
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"7", "7--app", strings.Repeat("a", 32)} {
		var asked string
		b.images = fakeImages{list: func(in *ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
			asked = aws.ToString(in.RepositoryName)
			return &ecr.DescribeImagesOutput{}, nil
		}}
		if _, err := b.Prune(t.Context(), 42, app, nil, nil); err != nil || asked != "liftoff_apps/prod/42-"+app {
			t.Fatalf("repository of %q = %q, %v", app, asked, err)
		}
	}
	for _, registry := range []string{
		testRegistry.host, testRegistry.host + "/7-bad", testRegistry.host + "/bad//prefix",
		testRegistry.host + "/" + strings.Repeat("a", 204), "https://" + testRegistry.host + "/prefix",
	} {
		if _, err := newBuilder(registry); err == nil || !strings.Contains(err.Error(), "LIFTOFF_AWS_APP_REGISTRY") {
			t.Fatalf("New with registry %q = %v, want a registry error", registry, err)
		}
	}
}

// 없던 저장소를 만드는 사이에 다른 쪽이 먼저 만들었으면, 그 저장소의 태그가 바뀌지 않는 설정일 때만 쓴다.
func TestBuildWithConcurrentlyCreatedRepository(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutability et.ImageTagMutability
		wantErr    string
	}{
		{"immutable tags", et.ImageTagMutabilityImmutable, ""},
		{"mutable tags", et.ImageTagMutabilityMutable, "could not prepare ECR repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				created := false
				builds := fakeBuilds{
					start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						return accepted("done"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) { return completed(), nil },
				}
				images := fakeImages{
					describe: func(*ecr.DescribeRepositoriesInput) (*ecr.DescribeRepositoriesOutput, error) {
						if !created {
							return nil, &et.RepositoryNotFoundException{}
						}
						return &ecr.DescribeRepositoriesOutput{Repositories: []et.Repository{{ImageTagMutability: tc.mutability}}}, nil
					},
					create: func(*ecr.CreateRepositoryInput) (*ecr.CreateRepositoryOutput, error) {
						created = true
						return nil, &et.RepositoryAlreadyExistsException{}
					},
					list: func(*ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
						return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String(testDigest)}}}, nil
					},
				}
				got, err := testBuilder(builds, images).Build(t.Context(), testRequest)
				if tc.wantErr != "" {
					requireFailure(t, err, tc.wantErr)
					return
				}
				if err != nil || !strings.HasSuffix(got.Image, "@"+testDigest) {
					t.Fatalf("Build = %+v, %v", got, err)
				}
			})
		})
	}
}

func TestPruneMissingRepository(t *testing.T) {
	b := testBuilder(nil, fakeImages{
		list: func(*ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
			return nil, &et.RepositoryNotFoundException{}
		},
	})
	removed, err := b.Prune(t.Context(), 42, "7--app", nil, []string{
		testRegistry.host + "/liftoff-apps/42-7--app@" + testDigest, testDigest,
	})
	if err != nil || len(removed) != 0 {
		t.Fatalf("Prune = %v, %v", removed, err)
	}
}
