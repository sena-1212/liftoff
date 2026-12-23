package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	pageSize = 100
	// maxPages는 쪽을 나누지 않고 부르는 옛 화면에 한 번에 주는 저장소와 브랜치의 쪽 수다.
	maxPages = 10
	// pagesAtOnce는 목록 하나에서 함께 읽는 쪽의 수다. 차례로 읽으면 큰 조직의 목록이 요청의 제한 시간을 넘는다.
	pagesAtOnce = 5

	// maxBody는 응답 하나에서 읽는 크기다. 저장소 100개의 응답은 1 MiB를 넘을 수 있다.
	maxBody = 10 << 20

	// defaultRetryAfter는 GitHub가 한도를 알리면서 다시 할 수 있는 시각을 주지 않았을 때 기다릴 시간이다.
	defaultRetryAfter = time.Minute
)

// ErrNotFound는 찾는 것이 없거나 사용자가 볼 수 없을 때 돌려준다. GitHub는 둘을 구분해 주지 않는다.
var ErrNotFound = errors.New("github: not found")

// RateLimitError는 GitHub의 요청 한도를 넘었다는 오류다.
type RateLimitError struct {
	// RetryAfter는 다시 요청할 수 있을 때까지의 시간이다.
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("github: rate limit exceeded, retry after %s", e.RetryAfter.Round(time.Second))
}

// Installation은 사용자의 계정이나 조직 하나에 설치된 GitHub App이다.
type Installation struct {
	ID      int64
	Account Account
}

// Account는 GitHub App을 설치한 개인이나 조직이다.
type Account struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// Repository는 사용자가 App에 열어 준 저장소다.
type Repository struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	// PushedAt은 마지막으로 푸시한 시각이다. 푸시한 적이 없으면 비어 있다.
	PushedAt time.Time `json:"pushed_at"`
}

// Page는 목록의 한 쪽이다.
type Page[T any] struct {
	Items []T
	// Total은 전체 개수다. GitHub가 알려 주지 않는 목록은 0이다.
	Total int
	// Last는 지금 아는 마지막 쪽 번호다.
	Last int
}

// InstallURL은 사용자가 App을 설치하고, 설치한 뒤에는 저장소를 더하고 빼는 GitHub의 주소다.
// 설치마다 있는 설정 주소(html_url)는 조직 관리자가 아니면 404라 쓰지 않는다.
func (l Login) InstallURL() string {
	return l.webURL() + "/apps/" + url.PathEscape(l.AppSlug) + "/installations/new"
}

// 아래 목록은 token의 사용자가 볼 수 있는 것만 돌려준다. token을 거절하면 ErrUnauthorized, 없으면 ErrNotFound,
// 한도를 넘었으면 *RateLimitError이고, 오류에는 응답 본문과 토큰이 들어 있지 않다. 기다리는 시간은 ctx로 정한다.

// Installations는 사용자가 쓸 수 있는 설치를 돌려준다. 일시 중지된 설치는 뺀다.
func (l Login) Installations(ctx context.Context, token string) ([]Installation, error) {
	var installations []Installation
	_, err := readPages(ctx, l, token, listInstallations, installationsPath, math.MaxInt, func(p installationsPage) {
		installations = append(installations, p.active()...)
	})
	if err != nil {
		return nil, err
	}
	return installations, nil
}

// HasInstallation은 사용자가 쓸 수 있는 설치인지 본다. 찾으면 남은 쪽은 읽지 않고, 다른 쪽이 실패했어도 있다고 답한다.
func (l Login) HasInstallation(ctx context.Context, token string, id int64) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var found atomic.Bool
	// 첫 쪽에서 대부분 찾으므로 혼자 읽고, 나머지는 몇 쪽씩 함께 읽는다.
	for number, last := 1, 1; number <= last; {
		lasts := make([]int, min(last-number+1, pagesAtOnce))
		var group errgroup.Group
		for i := range lasts {
			group.Go(func() error {
				page, err := l.InstallationsPage(ctx, token, number+i)
				if err != nil {
					return err
				}
				lasts[i] = page.Last
				if slices.ContainsFunc(page.Items, func(i Installation) bool { return i.ID == id }) {
					found.Store(true)
					cancel()
				}
				return nil
			})
		}
		err := group.Wait()
		if found.Load() {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		number += len(lasts)
		last = max(last, slices.Max(lasts))
	}
	return false, nil
}

// InstallationsPage는 Installations의 한 쪽이다.
func (l Login) InstallationsPage(ctx context.Context, token string, number int) (Page[Installation], error) {
	p, last, err := readPage[installationsPage](ctx, l, token, listInstallations, installationsPath, number)
	return Page[Installation]{Items: p.active(), Last: last}, err
}

const (
	installationsPath = "/user/installations"
	listInstallations = "list installations"
	listRepositories  = "list repositories"
	listBranches      = "list branches"
)

type installationsPage struct {
	Installations []struct {
		ID          int64   `json:"id"`
		Account     Account `json:"account"`
		SuspendedAt *string `json:"suspended_at"`
	} `json:"installations"`
}

// active는 일시 중지되지 않은 설치다.
func (p installationsPage) active() (list []Installation) {
	for _, i := range p.Installations {
		if i.SuspendedAt == nil {
			list = append(list, Installation{ID: i.ID, Account: i.Account})
		}
	}
	return list
}

type repositoriesPage struct {
	Total        int          `json:"total_count"`
	Repositories []Repository `json:"repositories"`
}

func repositoriesPath(installationID int64) string {
	return installationsPath + "/" + strconv.FormatInt(installationID, 10) + "/repositories"
}

type branchesPage []struct {
	Name string `json:"name"`
}

func (p branchesPage) names() (list []string) {
	for _, b := range p {
		list = append(list, b.Name)
	}
	return list
}

func branchesPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/branches"
}

// Repositories는 설치 하나에 열어 준 저장소를 이름순으로 돌려준다. truncated는 1,000개를 넘어 일부만 읽었다는 뜻이다.
func (l Login) Repositories(ctx context.Context, token string, installationID int64) (repositories []Repository, truncated bool, err error) {
	truncated, err = readPages(ctx, l, token, listRepositories, repositoriesPath(installationID), maxPages, func(p repositoriesPage) {
		repositories = append(repositories, p.Repositories...)
	})
	if err != nil {
		return nil, false, err
	}
	slices.SortFunc(repositories, func(a, b Repository) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return repositories, truncated, nil
}

// RepositoriesPage는 설치 하나에 열어 준 저장소의 한 쪽을 GitHub가 주는 순서로 돌려준다.
func (l Login) RepositoriesPage(ctx context.Context, token string, installationID int64, number int) (Page[Repository], error) {
	p, last, err := readPage[repositoriesPage](ctx, l, token, listRepositories, repositoriesPath(installationID), number)
	return Page[Repository]{Items: p.Repositories, Total: p.Total, Last: last}, err
}

// Branches는 저장소의 브랜치 이름을 돌려준다. truncated는 1,000개를 넘어 일부만 읽었다는 뜻이다.
func (l Login) Branches(ctx context.Context, token, owner, repo string) (branches []string, truncated bool, err error) {
	truncated, err = readPages(ctx, l, token, listBranches, branchesPath(owner, repo), maxPages, func(p branchesPage) {
		branches = append(branches, p.names()...)
	})
	if err != nil {
		return nil, false, err
	}
	return branches, truncated, nil
}

// BranchesPage는 저장소의 브랜치 이름의 한 쪽이다.
func (l Login) BranchesPage(ctx context.Context, token, owner, repo string, number int) (Page[string], error) {
	p, last, err := readPage[branchesPage](ctx, l, token, listBranches, branchesPath(owner, repo), number)
	return Page[string]{Items: p.names(), Last: last}, err
}

// readPage는 목록의 number쪽과 지금 아는 마지막 쪽 번호를 읽는다.
func readPage[P any](ctx context.Context, l Login, token, action, path string, number int) (page P, last int, err error) {
	header, err := l.get(ctx, token, action, fmt.Sprintf("%s?per_page=%d&page=%d", path, pageSize, number), &page)
	link := strings.Join(header.Values("Link"), ",")
	if err != nil || !strings.Contains(link, `rel="next"`) {
		return page, number, err
	}
	return page, max(lastPage(link), number+1), nil
}

// readPages는 목록을 앞에서부터 limit쪽까지 읽어 쪽의 순서대로 add를 부른다. 읽지 않은 쪽이 남았으면 truncated다.
func readPages[P any](ctx context.Context, l Login, token, action, path string, limit int, add func(P)) (truncated bool, err error) {
	// 마지막 쪽 번호를 알면 나머지를 함께 읽고, 모르면 last가 다음 쪽이라 차례로 읽는다.
	for number, last := 1, 1; number <= last; {
		if number > limit {
			return true, nil
		}
		pages := make([]P, min(last, limit)-number+1)
		lasts := make([]int, len(pages))
		// 한 쪽이 실패하면 나머지를 취소하고 처음 난 오류를 돌려준다.
		group, ctx := errgroup.WithContext(ctx)
		group.SetLimit(pagesAtOnce)
		for i := range pages {
			group.Go(func() (err error) {
				pages[i], lasts[i], err = readPage[P](ctx, l, token, action, path, number+i)
				return err
			})
		}
		if err := group.Wait(); err != nil {
			return false, err
		}
		for _, page := range pages {
			add(page)
		}
		number += len(pages)
		last = lasts[len(lasts)-1]
	}
	return false, nil
}

var lastPageLink = regexp.MustCompile(`[?&]page=(\d+)[^>]*>; rel="last"`)

// lastPage는 Link 헤더에 적힌 마지막 쪽 번호다. 없으면 0이다.
func lastPage(link string) int {
	match := lastPageLink.FindStringSubmatch(link)
	if match == nil {
		return 0
	}
	number, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return number
}

// get은 GitHub API의 path를 사용자의 토큰으로 읽어 out에 담고 응답 헤더를 돌려준다.
func (l Login) get(ctx context.Context, token, action, path string, out any) (http.Header, error) {
	return l.request(ctx, http.MethodGet, token, action, path, nil, out)
}

// request는 body가 nil이 아니면 JSON 본문으로 보낸다.
func (l Login) request(ctx context.Context, method, token, action, path string, body, out any) (http.Header, error) {
	base := l.APIURL
	if base == "" {
		base = defaultAPIURL
	}
	var content io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("github: %s: %w", action, err)
		}
		content = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, content)
	if err != nil {
		return nil, fmt.Errorf("github: %s: %w", action, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %s: %w", action, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && (method != http.MethodPost || resp.StatusCode != http.StatusCreated) {
		return nil, statusError(action, resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("github: %s: %w", action, ctx.Err())
		}
		return nil, fmt.Errorf("github: %s: unexpected response body", action)
	}
	return resp.Header, nil
}

var (
	errForbidden     = errors.New("status 403")
	errUnprocessable = errors.New("status 422")
)

func statusError(action string, resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("github: %s: status 401: %w", action, ErrUnauthorized)
	case http.StatusNotFound:
		return fmt.Errorf("github: %s: status 404: %w", action, ErrNotFound)
	case http.StatusForbidden, http.StatusTooManyRequests:
		if retryAfter, limited := rateLimit(resp, time.Now()); limited {
			return &RateLimitError{RetryAfter: retryAfter}
		}
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("github: %s: %w", action, errForbidden)
		}
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("github: %s: %w", action, errUnprocessable)
	}
	return fmt.Errorf("github: %s: status %d", action, resp.StatusCode)
}

// rateLimit은 403이나 429가 요청 한도 때문인지와 얼마 뒤에 다시 할 수 있는지를 GitHub가 정한 순서로 본다.
// retry-after가 있으면 그 시간, x-ratelimit-remaining이 0이면 x-ratelimit-reset까지, 둘 다 없는 429면 1분이다.
// 둘 다 없는 403은 한도가 아니라 권한 오류다.
func rateLimit(resp *http.Response, now time.Time) (retryAfter time.Duration, limited bool) {
	after, exhausted := resp.Header.Get("Retry-After"), resp.Header.Get("X-RateLimit-Remaining") == "0"
	if after == "" && !exhausted {
		return defaultRetryAfter, resp.StatusCode == http.StatusTooManyRequests
	}
	if seconds, err := strconv.ParseInt(after, 10, 32); err == nil {
		return max(time.Duration(seconds)*time.Second, time.Second), true
	}
	if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && exhausted {
		return max(time.Unix(reset, 0).Sub(now), time.Second), true
	}
	return defaultRetryAfter, true
}

func (l Login) Repository(ctx context.Context, token, owner, repo string) (Repository, error) {
	var result Repository
	_, err := l.get(ctx, token, "read repository", "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo), &result)
	if err == nil && (result.ID <= 0 || result.FullName == "") {
		err = errors.New("github: invalid repository")
	}
	return result, err
}

func (l Login) BranchHead(ctx context.Context, token, fullName, branch string) (string, string, error) {
	var result struct {
		Name   string
		Commit struct {
			SHA    string
			Commit struct{ Message string }
		}
	}
	_, err := l.get(ctx, token, "read branch", "/repos/"+fullName+"/branches/"+url.PathEscape(branch), &result)
	if err == nil && result.Name != "" && result.Name != branch {
		return "", "", ErrNotFound
	}
	if err == nil && result.Commit.SHA == "" {
		err = errors.New("github: missing commit")
	}
	line, _, _ := strings.Cut(result.Commit.Commit.Message, "\n")
	line = strings.TrimRight(strings.ReplaceAll(line, "\x00", ""), "\r")
	if title := []rune(line); len(title) > maxCommitTitle {
		line = string(title[:maxCommitTitle])
	}
	return result.Commit.SHA, line, err
}

// maxCommitTitle은 배포 기록에 남기는 커밋 메시지 첫 줄의 최대 글자 수다. 화면은 72자로 줄여 보여 준다.
const maxCommitTitle = 200

func (l Login) Dockerfile(ctx context.Context, token, fullName, sha string) error {
	var result json.RawMessage
	_, err := l.get(ctx, token, "read Dockerfile", "/repos/"+fullName+"/contents/Dockerfile?ref="+url.QueryEscape(sha), &result)
	if err != nil {
		return err
	}
	var file struct{ Type string }
	if result[0] == '[' {
		return ErrNotFound
	}
	if json.Unmarshal(result, &file) != nil || file.Type == "" {
		return errors.New("github: invalid file")
	}
	if file.Type != "file" {
		return ErrNotFound
	}
	return nil
}
