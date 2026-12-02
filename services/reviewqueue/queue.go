// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package reviewqueue builds the authenticated user's cross-repository review work queue.
package reviewqueue

import (
	"context"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Options controls the queue query.
type Options struct {
	db.ListOptions
	// Category optionally restricts the result to one review queue category.
	Category issues_model.ReviewQueueCategory
}

// Queue is one page of the review work queue together with the total number of
// entries matching the filter, before pagination.
type Queue struct {
	Entries []*issues_model.ReviewQueueEntry
	Total   int64
	// CategoryCounts counts all accessible entries per category, ignoring Options.Category.
	CategoryCounts map[issues_model.ReviewQueueCategory]int64
}

// List returns the current user's review work queue. Every entry is checked against
// the user's current repository permission and archived state, so permission loss or
// repository archiving removes the pull request (including its title) immediately.
func List(ctx context.Context, doer *user_model.User, opts Options) (*Queue, error) {
	opts.SetDefaultValues()

	issueIDs, err := issues_model.FindReviewQueueIssueIDs(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	if len(issueIDs) == 0 {
		return &Queue{Entries: []*issues_model.ReviewQueueEntry{}}, nil
	}

	issueList, err := issues_model.GetIssuesByIDs(ctx, issueIDs)
	if err != nil {
		return nil, err
	}
	if _, err := issueList.LoadRepositories(ctx); err != nil {
		return nil, err
	}

	teamIDs, err := issues_model.GetReviewQueueTeamIDs(ctx, doer.ID)
	if err != nil {
		return nil, err
	}

	entries := make([]*issues_model.ReviewQueueEntry, 0, len(issueList))
	categoryCounts := make(map[issues_model.ReviewQueueCategory]int64, 4)
	for _, issue := range issueList {
		if !issue.IsPull || issue.IsClosed || issue.Repo == nil {
			continue
		}
		repo := issue.Repo
		if repo.IsArchived {
			continue
		}

		permission, err := access_model.GetIndividualUserRepoPermission(ctx, repo, doer)
		if err != nil {
			return nil, err
		}
		// Read access to the pull request unit is required; a read-only team keeps the
		// repository-level AccessMode at None while its unit modes carry the read grant.
		// Lost collaborator/team access on a private repository makes the entry disappear
		// before any title is serialized.
		if !permission.CanRead(unit_model.TypePullRequests) {
			continue
		}

		pr, err := issues_model.GetPullRequestByIssueID(ctx, issue.ID)
		if err != nil {
			return nil, err
		}
		pr.Issue = issue

		headSHA, headCommitTime := resolveHeadCommit(ctx, pr, repo)

		latestReview, err := issues_model.GetLatestEffectiveReviewForReviewer(ctx, issue.ID, doer.ID)
		if err != nil {
			return nil, err
		}
		request, err := issues_model.GetLatestReviewRequestForReviewer(ctx, issue.ID, doer.ID, teamIDs)
		if err != nil {
			return nil, err
		}

		category := issues_model.ClassifyReviewQueueCategory(latestReview, headSHA)
		categoryCounts[category]++

		entry := &issues_model.ReviewQueueEntry{
			Issue:          issue,
			Pull:           pr,
			Category:       category,
			LatestReview:   latestReview,
			Request:        request,
			HeadCommitID:   headSHA,
			HeadCommitTime: headCommitTime,
			StateSinceUnix: stateSince(category, latestReview, request, headCommitTime, issue),
		}
		entries = append(entries, entry)
	}

	issues_model.SortReviewQueueEntries(entries)

	filtered := entries
	if opts.Category != "" {
		filtered = make([]*issues_model.ReviewQueueEntry, 0, len(entries))
		for _, entry := range entries {
			if entry.Category == opts.Category {
				filtered = append(filtered, entry)
			}
		}
	}

	total := int64(len(filtered))
	pageEntries := util.PaginateSlice(filtered, opts.Page, opts.PageSize)
	if pageEntries == nil {
		pageEntries = []*issues_model.ReviewQueueEntry{}
	}
	return &Queue{Entries: pageEntries, Total: total, CategoryCounts: categoryCounts}, nil
}

// resolveHeadCommit returns the current head commit SHA and committer time of the pull request.
// The head branch in the head repository is authoritative; the hidden refs/pull/<n>/head ref
// in the base repository is used as a fallback (notably for imported or cross-fork PRs).
func resolveHeadCommit(ctx context.Context, pr *issues_model.PullRequest, baseRepo *repo_model.Repository) (string, timeutil.TimeStamp) {
	if err := pr.LoadHeadRepo(ctx); err == nil && pr.HeadRepo != nil && pr.HeadBranch != "" {
		if headCommit := loadCommit(ctx, pr.HeadRepo, pr.HeadBranch); headCommit != nil {
			return headCommit.ID.String(), timeutil.TimeStamp(headCommit.Committer.When.Unix())
		}
	}

	if headCommit := loadCommit(ctx, baseRepo, pr.GetGitHeadRefName()); headCommit != nil {
		return headCommit.ID.String(), timeutil.TimeStamp(headCommit.Committer.When.Unix())
	}

	if sha, err := git.GetFullCommitID(ctx, baseRepo, pr.GetGitHeadRefName()); err == nil && sha != "" {
		return sha, 0
	}
	return "", 0
}

func loadCommit(ctx context.Context, repo *repo_model.Repository, ref string) *git.Commit {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, ref)
	if err != nil {
		return nil
	}
	return commit
}

// stateSince picks the timestamp that marks when the entry entered its category.
func stateSince(category issues_model.ReviewQueueCategory, latest, request *issues_model.Review, headTime timeutil.TimeStamp, issue *issues_model.Issue) timeutil.TimeStamp {
	switch category {
	case issues_model.ReviewQueuePendingFirstReview:
		if request != nil && request.CreatedUnix > 0 {
			return request.CreatedUnix
		}
		return issue.CreatedUnix
	case issues_model.ReviewQueueNeedsReReview:
		if headTime > 0 {
			return headTime
		}
		if latest != nil {
			return latest.UpdatedUnix
		}
		return issue.UpdatedUnix
	case issues_model.ReviewQueueWaitingAuthor, issues_model.ReviewQueueApproved:
		if latest != nil {
			return latest.CreatedUnix
		}
		return issue.UpdatedUnix
	default:
		return issue.UpdatedUnix
	}
}
