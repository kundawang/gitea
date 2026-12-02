// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	unit_model "gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/utils"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	"gitea.dev/services/reviewqueue"
)

// GetReviewQueue lists the authenticated user's cross-repository review work queue.
func GetReviewQueue(ctx *context.APIContext) {
	// swagger:operation GET /user/review_queue user userGetReviewQueue
	// ---
	// summary: List the authenticated user's review work queue
	// description: |
	//   Returns the open pull requests related to the authenticated user through review requests
	//   (personal or via teams, deduplicated per pull request) or through their own reviews.
	//   Each pull request is classified from the user's latest effective review and the current
	//   head commit into `pending_first_review`, `needs_re_review`, `waiting_author` or `approved`.
	//   Only repositories the user can currently read and that are not archived are returned;
	//   pull requests in repositories the user lost access to are omitted entirely.
	// produces:
	// - application/json
	// parameters:
	// - name: category
	//   in: query
	//   description: Only return entries of this category
	//   type: string
	//   enum: [pending_first_review, needs_re_review, waiting_author, approved]
	// - name: page
	//   in: query
	//   description: page number of results to return (1-based)
	//   type: integer
	// - name: limit
	//   in: query
	//   description: page size of results
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/ReviewQueueEntryList"
	//   "400":
	//     "$ref": "#/responses/error"
	//   "500":
	//     "$ref": "#/responses/error"

	if unit_model.TypePullRequests.UnitGlobalDisabled() {
		ctx.APIError(http.StatusNotFound, "pull requests are disabled")
		return
	}

	var category issues_model.ReviewQueueCategory
	if raw := ctx.FormString("category"); raw != "" {
		parsed, ok := issues_model.ParseReviewQueueCategory(raw)
		if !ok {
			ctx.APIError(http.StatusBadRequest, "invalid category: "+raw)
			return
		}
		category = parsed
	}

	opts := reviewqueue.Options{
		ListOptions: utils.GetListOptions(ctx),
		Category:    category,
	}
	queue, err := reviewqueue.List(ctx, ctx.Doer, opts)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	results := make([]*api.ReviewQueueEntry, 0, len(queue.Entries))
	for _, entry := range queue.Entries {
		permission, err := access_model.GetDoerRepoPermission(ctx, entry.Issue.Repo, ctx.Doer)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}

		item := &api.ReviewQueueEntry{
			Category:      string(entry.Category),
			PullRequestID: entry.Pull.ID,
			Number:        entry.Pull.Index,
			Title:         entry.Issue.Title,
			HTMLURL:       entry.Issue.HTMLURL(ctx),
			Repository:    convert.ToRepo(ctx, entry.Issue.Repo, permission),
			HeadCommitID:  entry.HeadCommitID,
		}
		if entry.Request != nil && entry.Request.CreatedUnix > 0 {
			requestedAt := entry.Request.CreatedUnix.AsTime()
			item.RequestedAt = &requestedAt
		}
		if entry.StateSinceUnix > 0 {
			stateSince := entry.StateSinceUnix.AsTime()
			item.StateSince = &stateSince
		}
		if entry.LatestReview != nil {
			entry.LatestReview.Issue = entry.Issue
			latestReview, err := convert.ToPullReview(ctx, entry.LatestReview, ctx.Doer)
			if err != nil {
				ctx.APIErrorInternal(err)
				return
			}
			item.LatestReview = latestReview
		}
		results = append(results, item)
	}

	ctx.SetLinkHeader(queue.Total, opts.PageSize)
	ctx.SetTotalCountHeader(queue.Total)
	ctx.JSON(http.StatusOK, results)
}
