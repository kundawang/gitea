// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"sort"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// ReviewQueueCategory is the lifecycle bucket of an open pull request in a user's review work queue.
type ReviewQueueCategory string

const (
	// ReviewQueuePendingFirstReview means the user has not published any effective review on the PR yet.
	ReviewQueuePendingFirstReview ReviewQueueCategory = "pending_first_review"
	// ReviewQueueNeedsReReview means the user's latest effective review was made on an older head commit.
	ReviewQueueNeedsReReview ReviewQueueCategory = "needs_re_review"
	// ReviewQueueWaitingAuthor means the latest review asks for changes or leaves feedback on the current head.
	ReviewQueueWaitingAuthor ReviewQueueCategory = "waiting_author"
	// ReviewQueueApproved means the user's latest effective review is an approval of the current head.
	ReviewQueueApproved ReviewQueueCategory = "approved"
)

// ParseReviewQueueCategory parses a category filter value. An empty value means no category filter.
func ParseReviewQueueCategory(value string) (ReviewQueueCategory, bool) {
	switch ReviewQueueCategory(value) {
	case ReviewQueuePendingFirstReview,
		ReviewQueueNeedsReReview,
		ReviewQueueWaitingAuthor,
		ReviewQueueApproved:
		return ReviewQueueCategory(value), true
	default:
		return "", false
	}
}

// Rank defines the default queue order: items waiting on the reviewer first,
// then items waiting on the author, finished approvals last.
func (c ReviewQueueCategory) Rank() int {
	switch c {
	case ReviewQueuePendingFirstReview:
		return 0
	case ReviewQueueNeedsReReview:
		return 1
	case ReviewQueueWaitingAuthor:
		return 2
	case ReviewQueueApproved:
		return 3
	default:
		return 99
	}
}

// ReviewQueueEntry is one deduplicated pull request in a user's review queue.
// Team and personal review requests for the same PR collapse into a single entry.
type ReviewQueueEntry struct {
	Issue        *Issue
	Pull         *PullRequest
	Category     ReviewQueueCategory
	LatestReview *Review
	Request      *Review

	HeadCommitID   string
	HeadCommitTime timeutil.TimeStamp
	// StateSinceUnix is when the entry entered its current category, used for stable ordering inside a category.
	StateSinceUnix timeutil.TimeStamp
}

// FindReviewQueueIssueIDs returns the distinct open pull request IDs related to the user through
// a personal review (any type) or a review request addressed to a team the user belongs to.
// Pull requests authored by the user are excluded: reviewers do not queue their own changes.
func FindReviewQueueIssueIDs(ctx context.Context, userID int64) ([]int64, error) {
	teamSubquery := builder.Select("team_id").
		From("team_user").
		Where(builder.Eq{"team_user.uid": userID})

	cond := builder.And(
		builder.Eq{"issue.is_pull": true},
		builder.Eq{"issue.is_closed": false},
		builder.Neq{"issue.poster_id": userID},
		builder.Or(
			builder.Eq{"review.reviewer_id": userID},
			builder.In("review.reviewer_team_id", teamSubquery),
		),
	)

	issueIDs := make([]int64, 0)
	err := db.GetEngine(ctx).
		Table("issue").
		Join("INNER", "review", "review.issue_id = issue.id").
		Where(cond).
		Distinct("issue.id").
		Find(&issueIDs)
	return issueIDs, err
}

// GetReviewQueueTeamIDs returns the IDs of the teams the user is a member of.
func GetReviewQueueTeamIDs(ctx context.Context, userID int64) ([]int64, error) {
	teamIDs := make([]int64, 0)
	err := db.GetEngine(ctx).
		Table("team_user").
		Where(builder.Eq{"uid": userID}).
		Cols("team_id").
		Find(&teamIDs)
	return teamIDs, err
}

// GetLatestEffectiveReviewForReviewer returns the user's newest published, non-dismissed review
// of a decision or comment type on the issue. Pending drafts and review requests are not reviews.
func GetLatestEffectiveReviewForReviewer(ctx context.Context, issueID, userID int64) (*Review, error) {
	review := new(Review)
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{
			"issue_id":           issueID,
			"reviewer_id":        userID,
			"reviewer_team_id":   0,
			"original_author_id": 0,
			"dismissed":          false,
		}).
		In("type", ReviewTypeApprove, ReviewTypeReject, ReviewTypeComment).
		Desc("id").
		Get(review)
	if err != nil || !has {
		return nil, err
	}
	return review, nil
}

// GetLatestReviewRequestForReviewer returns the newest review-request row addressed to the user
// personally or to one of their teams on the issue. It is used for the request timestamp and display.
func GetLatestReviewRequestForReviewer(ctx context.Context, issueID, userID int64, teamIDs []int64) (*Review, error) {
	subjectCond := builder.Cond(builder.Eq{"reviewer_id": userID, "reviewer_team_id": 0})
	if len(teamIDs) > 0 {
		subjectCond = subjectCond.Or(builder.In("reviewer_team_id", teamIDs))
	}

	review := new(Review)
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"issue_id": issueID, "type": ReviewTypeRequest}).
		And(subjectCond).
		Desc("id").
		Get(review)
	if err != nil || !has {
		return nil, err
	}
	return review, nil
}

// ClassifyReviewQueueCategory classifies an open pull request from the reviewer's latest effective
// review and the pull request's current head commit. A review whose commit differs from the head
// is stale and means the reviewer has to re-review the new commits.
func ClassifyReviewQueueCategory(latest *Review, headCommitID string) ReviewQueueCategory {
	if latest == nil {
		return ReviewQueuePendingFirstReview
	}
	if headCommitID != "" && latest.CommitID != "" && latest.CommitID != headCommitID {
		return ReviewQueueNeedsReReview
	}
	switch latest.Type {
	case ReviewTypeApprove:
		return ReviewQueueApproved
	case ReviewTypeReject, ReviewTypeComment:
		// A change request or feedback comment on the current head leaves the next move with the author.
		return ReviewQueueWaitingAuthor
	default:
		return ReviewQueuePendingFirstReview
	}
}

// SortReviewQueueEntries orders queue entries deterministically: category rank first,
// then the time the entry entered its category (longest waiting first), then issue ID
// as a unique tiebreaker so pagination is stable.
func SortReviewQueueEntries(entries []*ReviewQueueEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Category.Rank() != b.Category.Rank() {
			return a.Category.Rank() < b.Category.Rank()
		}
		if a.StateSinceUnix != b.StateSinceUnix {
			return a.StateSinceUnix < b.StateSinceUnix
		}
		return a.Issue.ID < b.Issue.ID
	})
}
