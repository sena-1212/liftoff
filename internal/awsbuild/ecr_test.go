package awsbuild

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
		var sizes []int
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
				sizes = append(sizes, len(in.ImageIds))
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
			!slices.Equal(sizes, []int{100, 2}) || len(removed) != 101 ||
			!slices.Contains(removed, ref(1)) || !slices.Contains(removed, ref(7)) {
			t.Fatalf("first prune = %d images, %v; batches %v", len(removed), err, sizes)
		}
		attempts++
		removed, err = b.Prune(t.Context(), 42, "7--app", keep, retired)
		if err != nil || !slices.Equal(removed, []string{ref(6)}) || len(entries) != 3 {
			t.Fatalf("second prune = %v, %v; %d images left", removed, err, len(entries))
		}
	})
}

func TestECRRepositoryNames(t *testing.T) {
	reg, err := parseRegistry(testRegistry.host+"/liftoff_apps/prod", "ap-southeast-2")
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"7", "7--app", strings.Repeat("a", 32)} {
		name, err := reg.repository(42, app)
		if err != nil || !repositoryName.MatchString(name) {
			t.Fatalf("repository(%q) = %q, %v", app, name, err)
		}
	}
	for _, registry := range []string{
		testRegistry.host, testRegistry.host + "/7-bad", testRegistry.host + "/bad//prefix",
		testRegistry.host + "/" + strings.Repeat("a", 204), "https://" + testRegistry.host + "/prefix",
	} {
		if _, err := parseRegistry(registry, "ap-southeast-2"); err == nil {
			t.Fatalf("accepted invalid registry %q", registry)
		}
	}
}

func TestEnsureRepositoryHandlesConcurrentCreation(t *testing.T) {
	describes := 0
	b := testBuilder(nil, fakeImages{
		describe: func(*ecr.DescribeRepositoriesInput) (*ecr.DescribeRepositoriesOutput, error) {
			describes++
			if describes == 1 {
				return nil, &et.RepositoryNotFoundException{}
			}
			return &ecr.DescribeRepositoriesOutput{Repositories: []et.Repository{{ImageTagMutability: et.ImageTagMutabilityImmutable}}}, nil
		},
		create: func(*ecr.CreateRepositoryInput) (*ecr.CreateRepositoryOutput, error) {
			return nil, &et.RepositoryAlreadyExistsException{}
		},
	})
	if err := b.ensureRepository(context.Background(), "liftoff-apps/42-7--app"); err != nil || describes != 2 {
		t.Fatalf("ensure repository = %v, describes = %d", err, describes)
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
