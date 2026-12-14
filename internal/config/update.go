//go:build windows && amd64

package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const updateCheckTimeout = 8 * time.Second

// UpdateCheckResult summarizes the outcome of querying GitHub's latest release endpoint.
type UpdateCheckResult struct {
	CurrentVersion string
	LatestVersion  string
	HasUpdate      bool
	NoReleaseYet   bool
	ReleaseURL     string
	PublishedAt    string
}

type githubReleasePayload struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
}

// CheckLatestRelease queries the GitHub Releases API for the newest published release of Soide.
func CheckLatestRelease(ctx context.Context, currentVersion string) (UpdateCheckResult, error) {
	client := &http.Client{Timeout: updateCheckTimeout}
	return checkLatestReleaseFromURL(ctx, LatestReleaseAPI, currentVersion, client)
}

func checkLatestReleaseFromURL(ctx context.Context, endpoint, currentVersion string, client *http.Client) (UpdateCheckResult, error) {
	current := NormalizeVersion(currentVersion)
	if current == "" {
		current = NormalizeVersion(AppVersion)
	}
	res := UpdateCheckResult{
		CurrentVersion: current,
		ReleaseURL:     ReleasesURL,
	}

	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return res, fmt.Errorf("构造更新请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Soide/"+current)

	if client == nil {
		client = &http.Client{Timeout: updateCheckTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return res, errors.New("连接 GitHub 超时，请稍后重试")
		}
		return res, errors.New("连接 GitHub 失败，请检查网络或代理设置")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotFound:
		res.NoReleaseYet = true
		return res, nil
	case http.StatusForbidden, http.StatusTooManyRequests:
		return res, errors.New("GitHub API 请求频率受限，请稍后再试")
	case http.StatusOK:
		// proceed
	default:
		return res, fmt.Errorf("GitHub 返回异常状态 (%d)", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return res, errors.New("读取版本响应失败")
	}
	var payload githubReleasePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return res, errors.New("解析版本信息失败")
	}
	if payload.Draft || strings.TrimSpace(payload.TagName) == "" {
		res.NoReleaseYet = true
		return res, nil
	}

	res.LatestVersion = NormalizeVersion(payload.TagName)
	if strings.HasPrefix(payload.HTMLURL, "https://github.com/") {
		res.ReleaseURL = payload.HTMLURL
	}
	if len(payload.PublishedAt) >= 10 {
		res.PublishedAt = payload.PublishedAt[:10]
	}
	res.HasUpdate = CompareSemver(res.LatestVersion, current) > 0
	return res, nil
}

// NormalizeVersion strips leading whitespace and a leading 'v'/'V' prefix.
func NormalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	return strings.TrimSpace(v)
}

// CompareSemver compares two semantic version strings (e.g., "0.2.0" vs "0.1.0-rc.1").
// Returns 1 if a > b, -1 if a < b, 0 if equal.
func CompareSemver(a, b string) int {
	aCore, aPre := splitSemver(NormalizeVersion(a))
	bCore, bPre := splitSemver(NormalizeVersion(b))

	for i := 0; i < 3; i++ {
		if aCore[i] > bCore[i] {
			return 1
		}
		if aCore[i] < bCore[i] {
			return -1
		}
	}

	// Stable release takes precedence over prerelease of the same numeric version.
	if aPre == "" && bPre == "" {
		return 0
	}
	if aPre == "" {
		return 1
	}
	if bPre == "" {
		return -1
	}
	return comparePrerelease(aPre, bPre)
}

func splitSemver(v string) ([3]int, string) {
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	var pre string
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	var nums [3]int
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err == nil && n >= 0 {
			nums[i] = n
		}
	}
	return nums, pre
}

func comparePrerelease(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := len(ap)
	if len(bp) < n {
		n = len(bp)
	}
	for i := 0; i < n; i++ {
		if ap[i] == bp[i] {
			continue
		}
		an, aErr := strconv.Atoi(ap[i])
		bn, bErr := strconv.Atoi(bp[i])
		switch {
		case aErr == nil && bErr == nil:
			if an > bn {
				return 1
			}
			return -1
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			if ap[i] > bp[i] {
				return 1
			}
			return -1
		}
	}
	if len(ap) > len(bp) {
		return 1
	}
	if len(ap) < len(bp) {
		return -1
	}
	return 0
}
