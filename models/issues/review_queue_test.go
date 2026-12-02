// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues_test

import (
	"testing"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
)

func TestClassifyReviewQueueCategory(t *testing.T) {
	const headSHA = "1111111111111111111111111111111111111111"
	const oldSHA = "2222222222222222222222222222222222222222"

	tests := []struct {
		name     string
		latest   *issues_model.Review
		headSHA  string
		expected issues_model.ReviewQueueCategory
	}{
		{
			name:     "no review means first review pending",
			latest:   nil,
			headSHA:  headSHA,
			expected: issues_model.ReviewQueuePendingFirstReview,
		},
		{
			name: "approval on current head is approved",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeApprove,
				CommitID: headSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueApproved,
		},
		{
			name: "change request on current head waits for author",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeReject,
				CommitID: headSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueWaitingAuthor,
		},
		{
			name: "comment on current head waits for author",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeComment,
				CommitID: headSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueWaitingAuthor,
		},
		{
			name: "approval on older commit needs re-review",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeApprove,
				CommitID: oldSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueNeedsReReview,
		},
		{
			name: "change request on older commit needs re-review",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeReject,
				CommitID: oldSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueNeedsReReview,
		},
		{
			name: "comment on older commit needs re-review",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeComment,
				CommitID: oldSHA,
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueNeedsReReview,
		},
		{
			name: "review without commit id on known head falls back to verdict",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeApprove,
				CommitID: "",
			},
			headSHA:  headSHA,
			expected: issues_model.ReviewQueueApproved,
		},
		{
			name: "unknown head with matching review commit falls back to verdict",
			latest: &issues_model.Review{
				Type:     issues_model.ReviewTypeReject,
				CommitID: headSHA,
			},
			headSHA:  "",
			expected: issues_model.ReviewQueueWaitingAuthor,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, issues_model.ClassifyReviewQueueCategory(tt.latest, tt.headSHA))
		})
	}
}

func TestParseReviewQueueCategory(t *testing.T) {
	for _, category := range []issues_model.ReviewQueueCategory{
		issues_model.ReviewQueuePendingFirstReview,
		issues_model.ReviewQueueNeedsReReview,
		issues_model.ReviewQueueWaitingAuthor,
		issues_model.ReviewQueueApproved,
	} {
		parsed, ok := issues_model.ParseReviewQueueCategory(string(category))
		assert.True(t, ok)
		assert.Equal(t, category, parsed)
	}

	_, ok := issues_model.ParseReviewQueueCategory("nonsense")
	assert.False(t, ok)
}

func TestSortReviewQueueEntries(t *testing.T) {
	entry := func(issueID int64, category issues_model.ReviewQueueCategory, since timeutil.TimeStamp) *issues_model.ReviewQueueEntry {
		return &issues_model.ReviewQueueEntry{
			Issue:          &issues_model.Issue{ID: issueID},
			Category:       category,
			StateSinceUnix: since,
		}
	}

	entries := []*issues_model.ReviewQueueEntry{
		entry(40, issues_model.ReviewQueueApproved, 100),
		entry(10, issues_model.ReviewQueueNeedsReReview, 300),
		entry(11, issues_model.ReviewQueueNeedsReReview, 200),
		entry(30, issues_model.ReviewQueueWaitingAuthor, 50),
		entry(2, issues_model.ReviewQueuePendingFirstReview, 900),
		entry(1, issues_model.ReviewQueuePendingFirstReview, 900),
	}

	issues_model.SortReviewQueueEntries(entries)

	got := make([]int64, 0, len(entries))
	categories := make([]issues_model.ReviewQueueCategory, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Issue.ID)
		categories = append(categories, e.Category)
	}

	// Category rank first: pending first, then re-review, waiting author, approved.
	assert.Equal(t, []issues_model.ReviewQueueCategory{
		issues_model.ReviewQueuePendingFirstReview,
		issues_model.ReviewQueuePendingFirstReview,
		issues_model.ReviewQueueNeedsReReview,
		issues_model.ReviewQueueNeedsReReview,
		issues_model.ReviewQueueWaitingAuthor,
		issues_model.ReviewQueueApproved,
	}, categories)
	// Within a category the oldest StateSince wins; equal timestamps break by issue ID.
	assert.Equal(t, []int64{1, 2, 11, 10, 30, 40}, got)
}
