// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/setting"
	"gitea.dev/services/context"
	"gitea.dev/services/reviewqueue"
)

const tplReviewQueue = "user/review_queue"

// ReviewQueue renders the authenticated user's cross-repository review work queue.
func ReviewQueue(ctx *context.Context) {
	if unit_model.TypePullRequests.UnitGlobalDisabled() {
		ctx.Status(http.StatusNotFound)
		return
	}

	categoryRaw := ctx.FormString("category")
	var category issues_model.ReviewQueueCategory
	if categoryRaw != "" {
		parsed, ok := issues_model.ParseReviewQueueCategory(categoryRaw)
		if !ok {
			ctx.NotFound()
			return
		}
		category = parsed
	}

	page := max(ctx.FormInt("page"), 1)
	pageSize := setting.UI.IssuePagingNum

	queue, err := reviewqueue.List(ctx, ctx.Doer, reviewqueue.Options{
		ListOptions: db.ListOptions{Page: page, PageSize: pageSize},
		Category:    category,
	})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	ctx.Data["Title"] = ctx.Tr("review_queue.title")
	ctx.Data["PageIsReviewQueue"] = true
	ctx.Data["ReviewQueue"] = queue
	ctx.Data["ActiveCategory"] = categoryRaw
	counts := make(map[string]int64, len(queue.CategoryCounts))
	var allCount int64
	for cat, count := range queue.CategoryCounts {
		counts[string(cat)] = count
		allCount += count
	}
	ctx.Data["CategoryCounts"] = counts
	ctx.Data["AllCount"] = allCount
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).
		TotalCount(queue.Total).
		PerPageLimit(pageSize).
		CurPage(page).
		Build()

	ctx.HTML(http.StatusOK, tplReviewQueue)
}
