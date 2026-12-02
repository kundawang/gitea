// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// ReviewQueue category values returned by the review work queue API.
const (
	ReviewQueueCategoryPendingFirstReview = "pending_first_review"
	ReviewQueueCategoryNeedsReReview      = "needs_re_review"
	ReviewQueueCategoryWaitingAuthor      = "waiting_author"
	ReviewQueueCategoryApproved           = "approved"
)

// ReviewQueueEntry represents one deduplicated open pull request in the
// authenticated user's cross-repository review work queue.
// swagger:model ReviewQueueEntry
type ReviewQueueEntry struct {
	// Category is the queue bucket of the pull request:
	// pending_first_review (awaiting the first review), needs_re_review (new commits
	// after the latest review), waiting_author (changes requested or feedback on the
	// current head), or approved (latest review approves the current head).
	Category string `json:"category"`
	// PullRequestID is the internal ID of the pull request.
	PullRequestID int64 `json:"pull_request_id"`
	// Number is the pull request number within its repository.
	Number int64 `json:"number"`
	// Title is the pull request title. Only returned for repositories the user can access.
	Title string `json:"title"`
	// HTMLURL is the web URL of the pull request.
	HTMLURL string `json:"html_url"`
	// Repository is the base repository of the pull request.
	Repository *Repository `json:"repository"`
	// HeadCommitID is the current head commit SHA of the pull request.
	HeadCommitID string `json:"head_commit_id"`
	// RequestedAt is when the latest matching review request was created.
	RequestedAt *time.Time `json:"requested_at,omitempty"`
	// StateSince is when the entry entered its current category.
	StateSince *time.Time `json:"state_since,omitempty"`
	// LatestReview is the user's latest effective review on the pull request, if any.
	LatestReview *PullReview `json:"latest_review,omitempty"`
}
