package awsbuild

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"
)

const (
	imageGrace  = time.Hour
	deleteLimit = 100
	// 이미 끝난 빌드를 순간 오류로 버리지 않게 다이제스트 조회를 다시 시도하는 한도다.
	digestDeadline = time.Minute
)

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (b *Builder) ensureRepository(ctx context.Context, repo string) error {
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	input := &ecr.DescribeRepositoriesInput{
		RegistryId: aws.String(b.registry.account), RepositoryNames: []string{repo},
	}
	out, err := b.images.DescribeRepositories(call, input)
	var missing *types.RepositoryNotFoundException
	if errors.As(err, &missing) {
		_, err = b.images.CreateRepository(call, &ecr.CreateRepositoryInput{
			RegistryId: input.RegistryId, RepositoryName: aws.String(repo),
			ImageTagMutability: types.ImageTagMutabilityImmutable,
		})
		var exists *types.RepositoryAlreadyExistsException
		if !errors.As(err, &exists) {
			return err
		}
		out, err = b.images.DescribeRepositories(call, input)
	}
	if err != nil {
		return err
	}
	if len(out.Repositories) != 1 || out.Repositories[0].ImageTagMutability != types.ImageTagMutabilityImmutable {
		return fmt.Errorf("repository %s must use immutable image tags", repo)
	}
	return nil
}

// imageDigest는 올린 이미지의 다이제스트를 조회한다. 권한 거부가 아니면 digestDeadline까지 다시 시도한다.
func (b *Builder) imageDigest(ctx context.Context, repo, tag string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, digestDeadline)
	defer cancel()
	delay := time.Second
	for {
		digest, err := b.findDigest(ctx, repo, tag)
		if err == nil {
			return digest, nil
		}
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "AccessDeniedException" || apiErr.ErrorCode() == "AccessDenied") {
			return "", err
		}
		b.log.Warn("could not read ECR image digest; trying again", "repository", repo, "tag", tag, "error", err)
		if pause(ctx, delay) != nil {
			return "", err
		}
		delay = min(2*delay, 10*time.Second)
	}
}

func (b *Builder) findDigest(ctx context.Context, repo, tag string) (string, error) {
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	out, err := b.images.DescribeImages(call, &ecr.DescribeImagesInput{
		RegistryId: aws.String(b.registry.account), RepositoryName: aws.String(repo),
		ImageIds: []types.ImageIdentifier{{ImageTag: aws.String(tag)}},
	})
	if err != nil {
		return "", err
	}
	if len(out.ImageDetails) == 1 {
		if digest := aws.ToString(out.ImageDetails[0].ImageDigest); digestPattern.MatchString(digest) {
			return digest, nil
		}
	}
	return "", fmt.Errorf("no valid image digest for %s:%s", repo, tag)
}

// Prune은 앱의 보관 집합을 지키고 정리 대상과 오래된 이미지의 다이제스트를 지운다.
func (b *Builder) Prune(ctx context.Context, appID int64, appName string, keep, retired []string) ([]string, error) {
	repo, err := b.registry.repository(appID, appName)
	if err != nil {
		return nil, err
	}
	prefix := b.registry.host + "/" + repo + "@"
	keepSet, retiredSet := imageSet(keep, prefix), imageSet(retired, prefix)
	cutoff := time.Now().Add(-imageGrace)
	ids := map[string]types.ImageIdentifier{}
	input := &ecr.DescribeImagesInput{RegistryId: aws.String(b.registry.account), RepositoryName: aws.String(repo)}
	for {
		call, cancel := context.WithTimeout(ctx, callTimeout)
		out, err := b.images.DescribeImages(call, input)
		cancel()
		if err != nil {
			var missing *types.RepositoryNotFoundException
			if errors.As(err, &missing) {
				return nil, nil
			}
			return nil, err
		}
		for _, detail := range out.ImageDetails {
			digest := aws.ToString(detail.ImageDigest)
			ref := prefix + digest
			old := detail.ImagePushedAt != nil && detail.ImagePushedAt.Before(cutoff)
			if digestPattern.MatchString(digest) && !keepSet[ref] && (retiredSet[ref] || old) {
				ids[digest] = types.ImageIdentifier{ImageDigest: detail.ImageDigest}
			}
		}
		if aws.ToString(out.NextToken) == "" {
			break
		}
		if aws.ToString(out.NextToken) == aws.ToString(input.NextToken) {
			return nil, errors.New("ECR image listing did not advance")
		}
		input.NextToken = out.NextToken
	}

	// 페이지를 다 읽은 뒤 지워야 삭제로 다음 페이지가 달라지지 않는다.
	var removed []string
	var pruneErr error
	batch := make([]types.ImageIdentifier, 0, len(ids))
	for _, id := range ids {
		batch = append(batch, id)
	}
	for start := 0; start < len(batch); start += deleteLimit {
		if ctx.Err() != nil {
			return removed, errors.Join(pruneErr, ctx.Err())
		}
		done, err := b.deleteImages(ctx, repo, prefix, batch[start:min(start+deleteLimit, len(batch))])
		removed = append(removed, done...)
		pruneErr = errors.Join(pruneErr, err)
	}
	return removed, pruneErr
}

func imageSet(images []string, prefix string) map[string]bool {
	set := make(map[string]bool)
	for _, image := range images {
		if digest, ok := strings.CutPrefix(image, prefix); ok && digestPattern.MatchString(digest) {
			set[image] = true
		}
	}
	return set
}

func (b *Builder) deleteImages(ctx context.Context, repo, prefix string, batch []types.ImageIdentifier) ([]string, error) {
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	out, err := b.images.BatchDeleteImage(call, &ecr.BatchDeleteImageInput{
		RegistryId: aws.String(b.registry.account), RepositoryName: aws.String(repo), ImageIds: batch,
	})
	if err != nil {
		return nil, err
	}
	var removed []string
	var deleteErr error
	for _, id := range out.ImageIds {
		removed = append(removed, prefix+aws.ToString(id.ImageDigest))
	}
	for _, failure := range out.Failures {
		var digest string
		if failure.ImageId != nil {
			digest = aws.ToString(failure.ImageId.ImageDigest)
		}
		if failure.FailureCode == types.ImageFailureCodeImageNotFound && digestPattern.MatchString(digest) {
			removed = append(removed, prefix+digest)
			continue
		}
		deleteErr = errors.Join(deleteErr, fmt.Errorf("ECR delete %s: %s: %s", digest, failure.FailureCode, aws.ToString(failure.FailureReason)))
	}
	return removed, deleteErr
}

// RemoveRepository는 앱 ID가 들어간 저장소만 지운다. 응답을 잃고 다시 지워도 성공이다.
func (b *Builder) RemoveRepository(ctx context.Context, appID int64, appName string) error {
	repo, err := b.registry.repository(appID, appName)
	if err != nil {
		return err
	}
	_, err = b.images.DeleteRepository(ctx, &ecr.DeleteRepositoryInput{RegistryId: aws.String(b.registry.account), RepositoryName: aws.String(repo), Force: true})
	var missing *types.RepositoryNotFoundException
	if errors.As(err, &missing) {
		return nil
	}
	return err
}
