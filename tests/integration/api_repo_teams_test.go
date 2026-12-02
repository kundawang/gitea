// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIRepoTeams(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// publicOrgRepo = org3/repo21
	publicOrgRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 32})
	// user4
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	session := loginUser(t, user.Name)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)

	// ListTeams
	req := NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/teams", publicOrgRepo.FullName())).
		AddTokenAuth(token)
	res := MakeRequest(t, req, http.StatusOK)
	teams := DecodeJSON(t, res, []*api.Team{})
	if assert.Len(t, teams, 2) {
		assert.Equal(t, "Owners", teams[0].Name)
		assert.True(t, teams[0].CanCreateOrgRepo)
		assert.Equal(t, []string{"repo.issues"}, teams[1].Units) // legacy dirty data, although the team.authorize is "owner", the units are also responded
		assert.Equal(t, api.AccessLevelNameOwner, teams[0].Permission)

		assert.Equal(t, "test_team", teams[1].Name)
		assert.False(t, teams[1].CanCreateOrgRepo)
		assert.Equal(t, []string{"repo.issues"}, teams[1].Units)
		assert.Equal(t, api.AccessLevelNameWrite, teams[1].Permission) // legacy dirty data, although the team.authorize is "write", the units are also responded
	}

	// IsTeam
	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), "Test_Team")).
		AddTokenAuth(token)
	res = MakeRequest(t, req, http.StatusOK)
	team := DecodeJSON(t, res, &api.Team{})
	assert.Equal(t, teams[1], team)

	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), "NonExistingTeam")).
		AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNotFound)

	// AddTeam with user4
	req = NewRequest(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), "team1")).
		AddTokenAuth(token)
	MakeRequest(t, req, http.StatusForbidden)

	adminTeam := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 12})
	targetTeam := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 2})
	existingTeam := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 7})
	assert.NoError(t, repo_service.TeamAddRepository(t.Context(), adminTeam, publicOrgRepo))
	user = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 28})
	token = getUserToken(t, user.Name, auth_model.AccessTokenScopeWriteRepository)
	req = NewRequest(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), targetTeam.Name)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusForbidden)
	assert.False(t, repo_service.HasRepository(t.Context(), targetTeam, publicOrgRepo.ID))
	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), existingTeam.Name)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusForbidden)
	assert.True(t, repo_service.HasRepository(t.Context(), existingTeam, publicOrgRepo.ID))

	// AddTeam with user2
	user = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	session = loginUser(t, user.Name)
	token = getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)
	req = NewRequest(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), "team1")).
		AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNoContent)
	MakeRequest(t, req, http.StatusUnprocessableEntity) // test duplicate request

	// DeleteTeam
	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/%s/teams/%s", publicOrgRepo.FullName(), "team1")).
		AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNoContent)
	MakeRequest(t, req, http.StatusUnprocessableEntity) // test duplicate request
}

// TestAPIRepoTeamPermissions manages two teams and one direct collaborator on a
// private organization repository: it grants permissions through the repository
// teams API, checks the merged effective permissions and real operations, then
// revokes the grants one by one and verifies the audit trail.
func TestAPIRepoTeamPermissions(t *testing.T) {
	// a real listener is needed so the git hooks of the branch creations can call back
	onGiteaRun(t, testAPIRepoTeamPermissions)
}

func testAPIRepoTeamPermissions(t *testing.T, _ *url.URL) {
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

	// privateOrgRepo = org3/repo3; team1 (user4) is assigned, test_team (user15) is not
	privateOrgRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	teamsURL := fmt.Sprintf("/api/v1/repos/%s/teams", privateOrgRepo.FullName())
	createBranch := func(token, name string, status int) {
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/branches", privateOrgRepo.FullName()),
			&api.CreateBranchRepoOption{BranchName: name}).AddTokenAuth(token)
		MakeRequest(t, req, status)
	}

	adminToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteOrganization)
	user4Token := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	user15Token := getUserToken(t, "user15", auth_model.AccessTokenScopeWriteRepository)

	getPermission := func(username string) api.AccessLevelName {
		req := NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/collaborators/%s/permission", privateOrgRepo.FullName(), username)).
			AddTokenAuth(adminToken)
		res := MakeRequest(t, req, http.StatusOK)
		return DecodeJSON(t, res, &api.RepoCollaboratorPermission{}).Permission
	}
	getRepoStatus := func(token string) int {
		req := NewRequest(t, "GET", "/api/v1/repos/"+privateOrgRepo.FullName()).AddTokenAuth(token)
		return MakeRequest(t, req, NoExpectedStatus).Code
	}

	// set team1 to read-only through the repository teams API
	req := NewRequestWithJSON(t, "PATCH", teamsURL+"/team1", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionRead}).
		AddTokenAuth(adminToken)
	res := MakeRequest(t, req, http.StatusOK)
	team := DecodeJSON(t, res, &api.Team{})
	assert.Equal(t, api.AccessLevelNameRead, team.Permission)

	// a read-only operator cannot change team grants
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/team1", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionWrite}).
		AddTokenAuth(user4Token)
	MakeRequest(t, req, http.StatusForbidden)
	req = NewRequest(t, "PUT", teamsURL+"/test_team").AddTokenAuth(user4Token)
	MakeRequest(t, req, http.StatusForbidden)
	req = NewRequest(t, "DELETE", teamsURL+"/team1").AddTokenAuth(user4Token)
	MakeRequest(t, req, http.StatusForbidden)

	// the owner team cannot be added, changed or removed
	req = NewRequest(t, "PUT", teamsURL+"/Owners").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusUnprocessableEntity)
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/Owners", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionRead}).
		AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusUnprocessableEntity)
	req = NewRequest(t, "DELETE", teamsURL+"/Owners").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusUnprocessableEntity)
	ownerTeam := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 1})
	assert.Equal(t, perm_model.AccessModeOwner, ownerTeam.AccessMode)
	assert.True(t, organization.HasTeamRepo(t.Context(), ownerTeam.OrgID, ownerTeam.ID, privateOrgRepo.ID))

	// a team of another organization cannot be modified through this repository
	for _, method := range []string{"PUT", "PATCH", "DELETE"} {
		req = NewRequestWithJSON(t, method, teamsURL+"/team13NotCreators", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionRead}).
			AddTokenAuth(adminToken)
		MakeRequest(t, req, http.StatusNotFound)
	}

	// the team must be assigned to the repository and a permission must be given
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/test_team", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionRead}).
		AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNotFound)
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/team1", &api.UpdateRepoTeamOption{}).AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusBadRequest)
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/team1", &api.UpdateRepoTeamOption{
		Permission: api.RepoWritePermissionRead,
		Units:      []string{"repo.code"},
		UnitsMap:   map[string]string{"repo.code": "read"},
	}).AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusBadRequest)

	// add the second team and let user4 join it
	req = NewRequest(t, "PUT", teamsURL+"/test_team").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)
	MakeRequest(t, req, http.StatusUnprocessableEntity) // test duplicate request
	req = NewRequest(t, "PUT", "/api/v1/teams/7/members/user4").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)

	// grant per-unit permissions: user15 can really write code with them
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/test_team", &api.UpdateRepoTeamOption{
		UnitsMap: map[string]string{"repo.code": "write", "repo.issues": "write"},
	}).AddTokenAuth(adminToken)
	res = MakeRequest(t, req, http.StatusOK)
	team = DecodeJSON(t, res, &api.Team{})
	assert.Equal(t, api.AccessLevelNameNone, team.Permission)
	assert.Equal(t, "write", team.UnitsMap["repo.code"])
	assert.Equal(t, "write", team.UnitsMap["repo.issues"])
	createBranch(user15Token, "user15-topic", http.StatusCreated)

	// switch the team to a plain write grant: effective permissions merge by highest level
	req = NewRequestWithJSON(t, "PATCH", teamsURL+"/test_team", &api.UpdateRepoTeamOption{Permission: api.RepoWritePermissionWrite}).
		AddTokenAuth(adminToken)
	res = MakeRequest(t, req, http.StatusOK)
	team = DecodeJSON(t, res, &api.Team{})
	assert.Equal(t, api.AccessLevelNameWrite, team.Permission)
	assert.Equal(t, api.AccessLevelNameWrite, getPermission("user15"))
	assert.Equal(t, api.AccessLevelNameWrite, getPermission("user4")) // max of team1 read and test_team write
	createBranch(user4Token, "user4-topic", http.StatusCreated)

	// add one direct collaborator with read permission
	readPermission := api.RepoWritePermissionRead
	req = NewRequestWithJSON(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/collaborators/user28", privateOrgRepo.FullName()),
		&api.AddCollaboratorOption{Permission: &readPermission}).AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)
	assert.Equal(t, api.AccessLevelNameRead, getPermission("user28"))

	// revoke test_team: user4 falls back to team1's read, the direct collaborator is unaffected
	req = NewRequest(t, "DELETE", teamsURL+"/test_team").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)
	MakeRequest(t, req, http.StatusUnprocessableEntity) // test duplicate request
	assert.Equal(t, api.AccessLevelNameRead, getPermission("user4"))
	createBranch(user4Token, "user4-topic-2", http.StatusForbidden)
	assert.Equal(t, http.StatusOK, getRepoStatus(user4Token))
	assert.Equal(t, http.StatusNotFound, getRepoStatus(user15Token))
	assert.Equal(t, api.AccessLevelNameRead, getPermission("user28"))

	// revoke team1: user4 loses all access, the direct collaborator still keeps theirs
	req = NewRequest(t, "DELETE", teamsURL+"/team1").AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)
	assert.Equal(t, http.StatusNotFound, getRepoStatus(user4Token))
	assert.Equal(t, api.AccessLevelNameRead, getPermission("user28"))

	// revoke the direct collaborator
	user28Token := getUserToken(t, "user28", auth_model.AccessTokenScopeReadRepository)
	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/%s/collaborators/user28", privateOrgRepo.FullName())).AddTokenAuth(adminToken)
	MakeRequest(t, req, http.StatusNoContent)
	assert.Equal(t, http.StatusNotFound, getRepoStatus(user28Token))

	// every grant and revocation left an audit record on the repository, in order
	events, _, err := audit_model.FindEvents(t.Context(), &audit_model.EventSearchOptions{
		ActionPrefix: "repository:collaborator",
		ScopeType:    audit_model.ScopeRepository,
		ScopeID:      privateOrgRepo.ID,
		Sort:         audit_model.SortTimestampAsc,
	})
	require.NoError(t, err)
	require.Len(t, events, 8)
	expectedMessages := []string{
		"Changed access of team team1 on repository org3/repo3 to read.",
		"Added team test_team as collaborator for repository org3/repo3.",
		"Changed access of team test_team on repository org3/repo3 to custom.",
		"Changed access of team test_team on repository org3/repo3 to write.",
		"Added user user28 as collaborator for repository org3/repo3 with access mode read.",
		"Removed team test_team as collaborator from repository org3/repo3.",
		"Removed team team1 as collaborator from repository org3/repo3.",
		"Removed collaborator user28 from repository org3/repo3.",
	}
	for i, message := range expectedMessages {
		assert.Equal(t, int64(2), events[i].ActorID)
		assert.Equal(t, message, events[i].Message)
	}
}
