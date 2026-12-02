// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// UpdateRepoTeamOption options when updating a team's permission on a repository
type UpdateRepoTeamOption struct {
	// All units have this permission (read/write/admin)
	Permission RepoWritePermission `json:"permission"`
	// example: ["repo.actions","repo.packages","repo.code","repo.issues","repo.ext_issues","repo.wiki","repo.pulls","repo.releases","repo.projects","repo.ext_wiki"]
	// Deprecated: This variable should be replaced by UnitsMap and will be dropped in later versions.
	Units []string `json:"units"`
	// example: {"repo.actions":"read","repo.packages":"read","repo.code":"write","repo.issues":"write","repo.ext_issues":"none","repo.wiki":"read","repo.pulls":"write","repo.releases":"none","repo.projects":"none","repo.ext_wiki":"none"}
	UnitsMap map[string]string `json:"units_map"`
}
