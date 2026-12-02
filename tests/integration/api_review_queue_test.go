// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIReviewQueue verifies the authenticated user's cross-repository review work queue:
// four categories, team/personal request deduplication, deterministic ordering and pagination,
// live updates after pushes / review withdrawal / permission loss / archiving, and no title
// leakage after access is revoked. The scenario uses two repositories and one reviewer with
// multiple reviews on the same pull request.
func TestAPIReviewQueue(t *testing.T) {
	// onGiteaRun starts a real listener so the git hooks triggered by file commits can call
	// back the private API; all HTTP assertions still go through the in-process router.
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		testReviewQueueScenario(t)
	})
}

func testReviewQueueScenario(t *testing.T) {
	suffix := strconv.FormatInt(time.Now().UnixNano()%1_000_000_000, 10)
	const owner = "user1"
	ownerAuth := basicAuthHeader(owner, userPassword)

	reviewer := "rq_rev_" + suffix
	reviewerAuth := basicAuthHeader(reviewer, userPassword)
	mustChangePassword := false

	// The reviewer account is created by the admin; basic auth is used for its API calls so
	// the scenario does not depend on token-scope form handling.
	MakeRequest(t, NewRequestWithJSON(t, http.MethodPost, "/api/v1/admin/users", &api.CreateUserOption{
		Username:           reviewer,
		Email:              reviewer + "@example.test",
		Password:           userPassword,
		MustChangePassword: &mustChangePassword,
	}).SetHeader("Authorization", ownerAuth), http.StatusCreated)

	// A session for the server-rendered page check.
	reviewerSession := loginUser(t, reviewer)

	ownerUser := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: owner})

	// Repository A: a private personal repository where the reviewer is a direct collaborator.
	repoAName := "rq-a-" + suffix
	repoA := createReviewQueueRepo(t, ownerAuth, "/api/v1/user/repos", &api.CreateRepoOption{
		Name: repoAName, Private: true, AutoInit: true, DefaultBranch: "master",
	})
	readPerm := api.RepoWritePermissionRead
	MakeRequest(t, NewRequestWithJSON(t, http.MethodPut,
		fmt.Sprintf("/api/v1/repos/%s/%s/collaborators/%s", owner, repoAName, reviewer),
		&api.AddCollaboratorOption{Permission: &readPerm},
	).SetHeader("Authorization", ownerAuth), http.StatusNoContent)

	// Repository B: a private organization repository; the reviewer gets access through a read
	// team that includes all organization repositories.
	orgName := "rqorg-" + suffix
	MakeRequest(t, NewRequestWithJSON(t, http.MethodPost, "/api/v1/orgs", &api.CreateOrgOption{
		UserName:   orgName,
		Visibility: "private",
	}).SetHeader("Authorization", ownerAuth), http.StatusCreated)

	teamResp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/orgs/%s/teams", orgName), &api.CreateTeamOption{
			Name:                    "rqteam",
			IncludesAllRepositories: true,
			Permission:              api.RepoWritePermissionRead,
			Units:                   []string{"repo.code", "repo.issues", "repo.pulls"},
		}).SetHeader("Authorization", ownerAuth), http.StatusCreated)
	team := DecodeJSON(t, teamResp, &api.Team{})

	MakeRequest(t, NewRequest(t, http.MethodPut,
		fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, reviewer),
	).SetHeader("Authorization", ownerAuth), http.StatusNoContent)

	repoBName := "rq-b-" + suffix
	repoB := createReviewQueueRepo(t, ownerAuth,
		fmt.Sprintf("/api/v1/orgs/%s/repos", orgName), &api.CreateRepoOption{
			Name: repoBName, Private: true, AutoInit: true, DefaultBranch: "master",
		})

	titleA1 := "RQ A1 first review " + suffix
	titleA2 := "RQ A2 re-review " + suffix
	titleB1 := "RQ B1 waiting author " + suffix
	titleB2 := "RQ B2 approved " + suffix

	a1Branch := "rq-a1-" + suffix
	a2Branch := "rq-a2-" + suffix
	b1Branch := "rq-b1-" + suffix
	b2Branch := "rq-b2-" + suffix

	createReviewQueueBranch(t, ownerUser, repoA.ID, "master", a1Branch, "a1.txt", "A1 initial\n")
	createReviewQueueBranch(t, ownerUser, repoA.ID, "master", a2Branch, "a2.txt", "A2 version one\n")
	createReviewQueueBranch(t, ownerUser, repoB.ID, "master", b1Branch, "b1.txt", "B1 version one\n")
	createReviewQueueBranch(t, ownerUser, repoB.ID, "master", b2Branch, "b2.txt", "B2 version one\n")

	a1 := createReviewQueuePR(t, ownerAuth, owner, repoAName, a1Branch, titleA1)
	a2 := createReviewQueuePR(t, ownerAuth, owner, repoAName, a2Branch, titleA2)
	b1 := createReviewQueuePR(t, ownerAuth, orgName, repoBName, b1Branch, titleB1)
	b2 := createReviewQueuePR(t, ownerAuth, orgName, repoBName, b2Branch, titleB2)

	// All four PRs are requested before any review: A1/A2 personally, B1/B2 both personally and via the team.
	requestReviewers(t, ownerAuth, owner, repoAName, a1.Index, []string{reviewer}, nil)
	requestReviewers(t, ownerAuth, owner, repoAName, a2.Index, []string{reviewer}, nil)
	requestReviewers(t, ownerAuth, orgName, repoBName, b1.Index, []string{reviewer}, []string{team.Name})
	requestReviewers(t, ownerAuth, orgName, repoBName, b2.Index, []string{reviewer}, []string{team.Name})

	// Phase 1: everything is pending first review; team+personal requests deduplicate to one entry per PR.
	queue, resp := getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, "4", resp.Header().Get("X-Total-Count"))
	require.Len(t, queue, 4)

	keys := reviewQueueKeys(queue)
	assert.Equal(t, []string{
		reviewQueueKey(owner, repoAName, a1.Index),
		reviewQueueKey(owner, repoAName, a2.Index),
		reviewQueueKey(orgName, repoBName, b1.Index),
		reviewQueueKey(orgName, repoBName, b2.Index),
	}, keys, "pending queue follows creation order via the stable tiebreaker")
	for _, entry := range queue {
		assert.Equal(t, api.ReviewQueueCategoryPendingFirstReview, entry.Category)
		assert.Nil(t, entry.LatestReview)
		assert.True(t, entry.Repository.Private)
	}
	// The two repository-B PRs each appear exactly once despite personal+team requests.
	assert.Len(t, filterReviewQueueByRepo(queue, orgName, repoBName), 2)

	// Phase 2: drive the lifecycle states with multiple reviews and a push.
	// A2: approve, then a second change-request review that supersedes the first; then a new push.
	submitReview(t, reviewerAuth, owner, repoAName, a2.Index, api.ReviewStateApproved, "looks good at version one")
	submitReview(t, reviewerAuth, owner, repoAName, a2.Index, api.ReviewStateRequestChanges, "second review: please adjust")
	pushReviewQueueCommit(t, ownerUser, repoA.ID, a2Branch, "a2-v2.txt", "A2 version two after review\n")

	// B1: change request on the current head, no new push -> waiting for the author.
	submitReview(t, reviewerAuth, orgName, repoBName, b1.Index, api.ReviewStateRequestChanges, "B1 please change")
	// B2: approval on the current head -> approved.
	b2Approval := submitReview(t, reviewerAuth, orgName, repoBName, b2.Index, api.ReviewStateApproved, "B2 approved")

	queue, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "4", resp.Header().Get("X-Total-Count"))
	require.Len(t, queue, 4)
	byKey := reviewQueueMap(queue)

	assert.Equal(t, api.ReviewQueueCategoryPendingFirstReview,
		byKey[reviewQueueKey(owner, repoAName, a1.Index)].Category, "A1 stays awaiting first review")
	a2Entry := byKey[reviewQueueKey(owner, repoAName, a2.Index)]
	assert.Equal(t, api.ReviewQueueCategoryNeedsReReview, a2Entry.Category, "A2's latest review is older than the pushed head")
	assert.NotEqual(t, a2Entry.LatestReview.CommitID, a2Entry.HeadCommitID)
	assert.Equal(t, api.ReviewStateRequestChanges, a2Entry.LatestReview.State, "the second review is the effective one")
	assert.Equal(t, api.ReviewQueueCategoryWaitingAuthor,
		byKey[reviewQueueKey(orgName, repoBName, b1.Index)].Category, "B1 waits for the author")
	b2Entry := byKey[reviewQueueKey(orgName, repoBName, b2.Index)]
	assert.Equal(t, api.ReviewQueueCategoryApproved, b2Entry.Category, "B2 approved on current head")
	assert.Equal(t, b2Approval.ID, b2Entry.LatestReview.ID)
	assert.Equal(t, b2Entry.LatestReview.CommitID, b2Entry.HeadCommitID)

	// Default ordering follows the category workflow rank.
	assert.Equal(t, []string{
		reviewQueueKey(owner, repoAName, a1.Index),
		reviewQueueKey(owner, repoAName, a2.Index),
		reviewQueueKey(orgName, repoBName, b1.Index),
		reviewQueueKey(orgName, repoBName, b2.Index),
	}, reviewQueueKeys(queue))

	// Pagination and total are stable under the same filter.
	page1, page1Resp := getReviewQueue(t, reviewerAuth, "?limit=2&page=1")
	assert.Equal(t, "4", page1Resp.Header().Get("X-Total-Count"))
	assert.Contains(t, page1Resp.Header().Get("Link"), "/user/review_queue")
	require.Len(t, page1, 2)
	assert.Equal(t, titleA1, page1[0].Title)
	assert.Equal(t, titleA2, page1[1].Title)

	page2, page2Resp := getReviewQueue(t, reviewerAuth, "?limit=2&page=2")
	assert.Equal(t, "4", page2Resp.Header().Get("X-Total-Count"))
	require.Len(t, page2, 2)
	assert.Equal(t, titleB1, page2[0].Title)
	assert.Equal(t, titleB2, page2[1].Title)

	// Repeating the same page returns the exact same payload.
	page1Body := getReviewQueueBody(t, reviewerAuth, "?limit=2&page=1")
	page1AgainBody := getReviewQueueBody(t, reviewerAuth, "?limit=2&page=1")
	assert.Equal(t, page1Body, page1AgainBody, "same filter/page returns identical order and payload")

	needsReReview, needsResp := getReviewQueue(t, reviewerAuth, "?category=needs_re_review")
	assert.Equal(t, "1", needsResp.Header().Get("X-Total-Count"))
	require.Len(t, needsReReview, 1)
	assert.Equal(t, titleA2, needsReReview[0].Title)

	approved, approvedResp := getReviewQueue(t, reviewerAuth, "?category=approved")
	assert.Equal(t, "1", approvedResp.Header().Get("X-Total-Count"))
	require.Len(t, approved, 1)
	assert.Equal(t, titleB2, approved[0].Title)

	MakeRequest(t, NewRequestf(t, http.MethodGet, "/api/v1/user/review_queue?category=bogus").
		SetHeader("Authorization", reviewerAuth), http.StatusBadRequest)

	// The server-rendered queue page shows all entries to the signed-in reviewer.
	htmlResp := reviewerSession.MakeRequest(t, NewRequest(t, http.MethodGet, "/review-queue"), http.StatusOK)
	htmlBody := htmlResp.Body.String()
	for _, title := range []string{titleA1, titleA2, titleB1, titleB2} {
		assert.Contains(t, htmlBody, title)
	}
	htmlApproved := reviewerSession.MakeRequest(t,
		NewRequest(t, http.MethodGet, "/review-queue?category=approved"), http.StatusOK)
	assert.Contains(t, htmlApproved.Body.String(), titleB2)
	assert.NotContains(t, htmlApproved.Body.String(), titleA1)

	// The pull request overview links to the queue.
	pullsPage := reviewerSession.MakeRequest(t, NewRequest(t, http.MethodGet, "/pulls"), http.StatusOK)
	assert.Contains(t, pullsPage.Body.String(), "/review-queue")
	assert.Contains(t, pullsPage.Body.String(), "Review queue")

	// Phase 3: withdrawing the B2 approval removes its consumed request state from the queue;
	// a fresh review request brings it back as awaiting first review.
	MakeRequest(t, NewRequest(t, http.MethodDelete,
		fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/reviews/%d", orgName, repoBName, b2.Index, b2Approval.ID),
	).SetHeader("Authorization", reviewerAuth), http.StatusNoContent)

	queue, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "3", resp.Header().Get("X-Total-Count"))
	assert.NotContains(t, getReviewQueueBody(t, reviewerAuth, ""), titleB2)
	assert.Len(t, reviewQueueMap(queue), 3)

	requestReviewers(t, ownerAuth, orgName, repoBName, b2.Index, []string{reviewer}, nil)
	queue, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "4", resp.Header().Get("X-Total-Count"))
	byKey = reviewQueueMap(queue)
	assert.Equal(t, api.ReviewQueueCategoryPendingFirstReview,
		byKey[reviewQueueKey(orgName, repoBName, b2.Index)].Category, "re-request after withdrawal is a first review again")

	// Phase 4a: archiving repository A hides its entries even though access is still present.
	_, err := db.GetEngine(t.Context()).ID(repoA.ID).Cols("is_archived").
		Update(&repo_model.Repository{IsArchived: true})
	require.NoError(t, err)
	_, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "2", resp.Header().Get("X-Total-Count"))
	archivedBody := getReviewQueueBody(t, reviewerAuth, "")
	assert.NotContains(t, archivedBody, titleA1)
	assert.NotContains(t, archivedBody, titleA2)
	assert.Contains(t, archivedBody, titleB1)
	assert.Contains(t, archivedBody, titleB2)

	// Unarchive restores the entries.
	_, err = db.GetEngine(t.Context()).ID(repoA.ID).Cols("is_archived").
		Update(&repo_model.Repository{IsArchived: false})
	require.NoError(t, err)
	_, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "4", resp.Header().Get("X-Total-Count"))

	// Phase 4b: revoke personal access to repository A.
	MakeRequest(t, NewRequest(t, http.MethodDelete,
		fmt.Sprintf("/api/v1/repos/%s/%s/collaborators/%s", owner, repoAName, reviewer),
	).SetHeader("Authorization", ownerAuth), http.StatusNoContent)
	_, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, "2", resp.Header().Get("X-Total-Count"))
	lostAccessBody := getReviewQueueBody(t, reviewerAuth, "")
	assert.NotContains(t, lostAccessBody, titleA1)
	assert.NotContains(t, lostAccessBody, titleA2)
	assert.Contains(t, lostAccessBody, titleB1)
	assert.Contains(t, lostAccessBody, titleB2)

	// The lost repository's PR is not even addressable through the API anymore.
	MakeRequest(t, NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/%s/pulls/%d", owner, repoAName, a1.Index).
		SetHeader("Authorization", reviewerAuth), http.StatusNotFound)

	// Phase 4c: remove the reviewer from the organization team -> repository B access is gone too.
	MakeRequest(t, NewRequest(t, http.MethodDelete,
		fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, reviewer),
	).SetHeader("Authorization", ownerAuth), http.StatusNoContent)
	queue, resp = getReviewQueue(t, reviewerAuth, "")
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, "0", resp.Header().Get("X-Total-Count"))
	assert.Len(t, queue, 0)

	// No private PR title or repository name leaks after total access loss.
	finalBody := getReviewQueueBody(t, reviewerAuth, "")
	assert.JSONEq(t, `[]`, finalBody)
	for _, title := range []string{titleA1, titleA2, titleB1, titleB2} {
		assert.NotContains(t, finalBody, title)
	}
	assert.NotContains(t, finalBody, repoAName)
	assert.NotContains(t, finalBody, repoBName)
	assert.NotContains(t, finalBody, orgName)

	MakeRequest(t, NewRequestf(t, http.MethodGet, "/api/v1/repos/%s/%s/pulls/%d", orgName, repoBName, b1.Index).
		SetHeader("Authorization", reviewerAuth), http.StatusNotFound)
}

func basicAuthHeader(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func createReviewQueueRepo(t *testing.T, auth, path string, opts *api.CreateRepoOption) *api.Repository {
	t.Helper()
	resp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost, path, opts).
		SetHeader("Authorization", auth), http.StatusCreated)
	return DecodeJSON(t, resp, &api.Repository{})
}

func createReviewQueueBranch(t *testing.T, owner *user_model.User, repoID int64, oldBranch, newBranch, path, content string) {
	t.Helper()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
	_, err := createFileInBranch(owner, repo, createFileInBranchOptions{
		OldBranch:     oldBranch,
		NewBranch:     newBranch,
		CommitMessage: "create " + path,
	}, map[string]string{path: content})
	require.NoError(t, err)
}

func pushReviewQueueCommit(t *testing.T, owner *user_model.User, repoID int64, branch, path, content string) {
	t.Helper()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
	_, err := createFileInBranch(owner, repo, createFileInBranchOptions{
		OldBranch:     branch,
		CommitMessage: "push " + path,
	}, map[string]string{path: content})
	require.NoError(t, err)
}

func createReviewQueuePR(t *testing.T, auth, owner, repo, branch, title string) *api.PullRequest {
	t.Helper()
	resp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/pulls", owner, repo),
		&api.CreatePullRequestOption{Title: title, Head: branch, Base: "master"},
	).SetHeader("Authorization", auth), http.StatusCreated)
	return DecodeJSON(t, resp, &api.PullRequest{})
}

func requestReviewers(t *testing.T, auth, owner, repo string, index int64, reviewers, teamReviewers []string) {
	t.Helper()
	resp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/requested_reviewers", owner, repo, index),
		&api.PullReviewRequestOptions{Reviewers: reviewers, TeamReviewers: teamReviewers},
	).SetHeader("Authorization", auth), http.StatusCreated)
	_ = DecodeJSON(t, resp, []*api.PullReview{})
}

func submitReview(t *testing.T, auth, owner, repo string, index int64, event api.ReviewStateType, body string) *api.PullReview {
	t.Helper()
	resp := MakeRequest(t, NewRequestWithJSON(t, http.MethodPost,
		fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/reviews", owner, repo, index),
		&api.CreatePullReviewOptions{Event: event, Body: body},
	).SetHeader("Authorization", auth), http.StatusOK)
	return DecodeJSON(t, resp, &api.PullReview{})
}

func getReviewQueue(t *testing.T, auth, query string) ([]*api.ReviewQueueEntry, *httptest.ResponseRecorder) {
	t.Helper()
	resp := MakeRequest(t, NewRequestf(t, http.MethodGet, "/api/v1/user/review_queue%s", query).
		SetHeader("Authorization", auth), http.StatusOK)
	return DecodeJSON(t, resp, []*api.ReviewQueueEntry{}), resp
}

func getReviewQueueBody(t *testing.T, auth, query string) string {
	t.Helper()
	resp := MakeRequest(t, NewRequestf(t, http.MethodGet, "/api/v1/user/review_queue%s", query).
		SetHeader("Authorization", auth), http.StatusOK)
	return resp.Body.String()
}

func reviewQueueKey(owner, repo string, index int64) string {
	return fmt.Sprintf("%s/%s#%d", owner, repo, index)
}

func reviewQueueMap(entries []*api.ReviewQueueEntry) map[string]*api.ReviewQueueEntry {
	result := make(map[string]*api.ReviewQueueEntry, len(entries))
	for _, entry := range entries {
		result[reviewQueueKey(entry.Repository.Owner.UserName, entry.Repository.Name, entry.Number)] = entry
	}
	return result
}

func reviewQueueKeys(entries []*api.ReviewQueueEntry) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, reviewQueueKey(entry.Repository.Owner.UserName, entry.Repository.Name, entry.Number))
	}
	return keys
}

func filterReviewQueueByRepo(entries []*api.ReviewQueueEntry, owner, repo string) []*api.ReviewQueueEntry {
	result := make([]*api.ReviewQueueEntry, 0)
	for _, entry := range entries {
		if entry.Repository.Owner.UserName == owner && entry.Repository.Name == repo {
			result = append(result, entry)
		}
	}
	return result
}
