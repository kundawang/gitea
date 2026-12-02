// Copyright 2020 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/http"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/audit"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	org_service "gitea.dev/services/org"
	repo_service "gitea.dev/services/repository"
)

// ListTeams list a repository's teams
func ListTeams(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/teams repository repoListTeams
	// ---
	// summary: List a repository's teams
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/TeamList"
	//   default:
	//     "$ref": "#/responses/error"

	if !ctx.Repo.Owner.IsOrganization() {
		ctx.APIError(http.StatusMethodNotAllowed, "repo is not owned by an organization")
		return
	}

	teams, err := organization.GetRepoTeams(ctx, ctx.Repo.Repository.OwnerID, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	apiTeams, err := convert.ToTeams(ctx, teams, false)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	ctx.JSON(http.StatusOK, apiTeams)
}

// IsTeam check if a team is assigned to a repository
func IsTeam(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/teams/{team} repository repoCheckTeam
	// ---
	// summary: Check if a team is assigned to a repository
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: team
	//   in: path
	//   description: team name
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/Team"
	//   default:
	//     "$ref": "#/responses/error"

	if !ctx.Repo.Owner.IsOrganization() {
		ctx.APIError(http.StatusMethodNotAllowed, "repo is not owned by an organization")
		return
	}

	team := getTeamByParam(ctx)
	if team == nil {
		return
	}

	if repo_service.HasRepository(ctx, team, ctx.Repo.Repository.ID) {
		apiTeam, err := convert.ToTeam(ctx, team)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		ctx.JSON(http.StatusOK, apiTeam)
		return
	}

	ctx.APIErrorNotFound()
}

// AddTeam add a team to a repository
func AddTeam(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/teams/{team} repository repoAddTeam
	// ---
	// summary: Add a team to a repository
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: team
	//   in: path
	//   description: team name
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"

	changeRepoTeam(ctx, true)
}

// UpdateTeam update the permission of a team assigned to a repository
func UpdateTeam(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/teams/{team} repository repoUpdateTeam
	// ---
	// summary: Update the permission of a team assigned to a repository
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: team
	//   in: path
	//   description: team name
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/UpdateRepoTeamOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Team"
	//   default:
	//     "$ref": "#/responses/error"

	if !canChangeOrgRepoTeam(ctx) {
		return
	}

	team := getTeamByParam(ctx)
	if team == nil {
		return
	}
	if team.IsOwnerTeam() {
		ctx.APIError(http.StatusUnprocessableEntity, "the owner team's permission cannot be changed")
		return
	}
	if !repo_service.HasRepository(ctx, team, ctx.Repo.Repository.ID) {
		ctx.APIErrorNotFound()
		return
	}
	if err := team.LoadUnits(ctx); err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	form := web.GetForm[*api.UpdateRepoTeamOption](ctx)
	changed, err := org_service.AssignTeamPermissionUnits(team, string(form.Permission), form.Units, form.UnitsMap)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	if changed {
		if err := org_service.UpdateTeam(ctx, team, true, false); err != nil {
			ctx.APIErrorAuto(err)
			return
		}
		accessMode := team.AccessMode.ToString()
		if team.AccessMode == perm.AccessModeNone {
			accessMode = "custom" // per-unit levels, no single access mode
		}
		audit.Record(ctx, audit_model.RepositoryCollaboratorTeamAccess, ctx.Repo.Repository, "team", team.Name, "access_mode", accessMode)
	}

	apiTeam, err := convert.ToTeam(ctx, team)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, apiTeam)
}

// DeleteTeam delete a team from a repository
func DeleteTeam(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/teams/{team} repository repoDeleteTeam
	// ---
	// summary: Delete a team from a repository
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: team
	//   in: path
	//   description: team name
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"

	changeRepoTeam(ctx, false)
}

func changeRepoTeam(ctx *context.APIContext, add bool) {
	if !canChangeOrgRepoTeam(ctx) {
		return
	}

	team := getTeamByParam(ctx)
	if team == nil {
		return
	}
	if team.IsOwnerTeam() {
		ctx.APIError(http.StatusUnprocessableEntity, "the owner team cannot be added to or removed from a repository")
		return
	}

	repoHasTeam := repo_service.HasRepository(ctx, team, ctx.Repo.Repository.ID)
	var err error
	if add {
		if repoHasTeam {
			ctx.APIError(http.StatusUnprocessableEntity, fmt.Sprintf("team '%s' is already added to repo", team.Name))
			return
		}
		err = repo_service.TeamAddRepository(ctx, team, ctx.Repo.Repository)
	} else {
		if !repoHasTeam {
			ctx.APIError(http.StatusUnprocessableEntity, fmt.Sprintf("team '%s' was not added to repo", team.Name))
			return
		}
		err = repo_service.RemoveRepositoryFromTeam(ctx, team, ctx.Repo.Repository.ID)
	}
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	ctx.Status(http.StatusNoContent)
}

func canChangeOrgRepoTeam(ctx *context.APIContext) bool {
	canChange := access_model.CanDoerManageOrgRepoCollaboratorTeam(ctx, ctx.Repo.Repository, &ctx.Repo.Permission)
	if !canChange {
		ctx.APIError(http.StatusForbidden, "No permission to change organization repository's team")
		return false
	}
	return true
}

func getTeamByParam(ctx *context.APIContext) *organization.Team {
	team, err := organization.GetTeam(ctx, ctx.Repo.Owner.ID, ctx.PathParam("team"))
	if err != nil {
		if organization.IsErrTeamNotExist(err) {
			ctx.APIError(http.StatusNotFound, err.Error())
			return nil
		}
		ctx.APIErrorInternal(err)
		return nil
	}
	return team
}
