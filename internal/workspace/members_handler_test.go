package workspace

import (
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/response"
)

// newMemberTestAPI is newTestAPI with the member routes too, on members, behind
// the same RequireAuth. Both sets of routes are on one engine, as in the app.
func newMemberTestAPI(t *testing.T, repo Repository, members MemberRepository) testAPI {
	t.Helper()
	api := newTestAPI(t, repo)
	authn := auth.NewAuthenticator(api.tokens, notRevoked{}, slog.New(slog.DiscardHandler))
	RegisterMemberRoutes(api.r, NewMemberHandler(NewMemberService(members)), gin.HandlersChain{authn.RequireAuth()})
	return api
}

// memberFields are the fields of a MemberResponse, in order.
var memberFields = []string{"email", "joinedAt", "memberId", "name", "role", "userId"}

// wantMessage fails the test unless body is an error body with the message
// want.
func wantMessage(t *testing.T, label string, body []byte, want string) {
	t.Helper()
	var got response.Failure
	decode(t, body, &got)
	if got.Message != want {
		t.Errorf("%s: got message %q, want %q", label, got.Message, want)
	}
}

// Every member route needs a signed-in user.
func TestMemberRoutesNeedAToken(t *testing.T) {
	api := newMemberTestAPI(t, newFakeRepository(), newFakeMemberRepository())
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/workspaces/100/members"},
		{http.MethodPatch, "/workspaces/100/members/1003"},
		{http.MethodDelete, "/workspaces/100/members/1003"},
		{http.MethodDelete, "/workspaces/100/members/me"},
	} {
		api.expect(t, r.method+" "+r.path, 0, r.method, r.path, `{"role":"editor"}`, http.StatusUnauthorized)
	}
}

// DELETE …/members/me reaches Leave, not Remove with the member id "me": the
// user leaves (or, as the owner, gets Leave's own refusal), and DeleteMember
// never runs. A number still reaches Remove, and so does any other word, like
// one that only starts with "me", which Remove refuses as a bad id.
func TestDeleteMembersMeIsLeave(t *testing.T) {
	repo := newFakeMemberRepository()
	api := newMemberTestAPI(t, newFakeRepository(), repo)

	var left success[map[string]string]
	decode(t, api.expect(t, "member, DELETE me", member, http.MethodDelete, "/workspaces/100/members/me", "", http.StatusOK), &left)
	if left.Data["message"] != "You left the workspace" || !slices.Equal(repo.calls, []string{"DeleteOwnMembership"}) {
		t.Errorf("member, DELETE me: got %+v and ran %v, want You left the workspace, by DeleteOwnMembership only", left.Data, repo.calls)
	}
	if _, ok := repo.members[memberRow]; ok {
		t.Error("member, DELETE me: the member is still in the workspace")
	}

	body := api.expect(t, "owner, DELETE me", owner, http.MethodDelete, "/workspaces/100/members/me", "", http.StatusBadRequest)
	wantMessage(t, "owner, DELETE me", body, "The owner cannot leave. Delete the workspace instead.")

	repo.calls = nil
	var removed success[map[string]string]
	decode(t, api.expect(t, "owner, DELETE 1002", owner, http.MethodDelete, "/workspaces/100/members/1002", "", http.StatusOK), &removed)
	if removed.Data["message"] != "Member removed" || !slices.Equal(repo.calls, []string{"DeleteMember"}) {
		t.Errorf("owner, DELETE 1002: got %+v and ran %v, want Member removed, by DeleteMember only", removed.Data, repo.calls)
	}

	repo.calls = nil
	for _, word := range []string{"meow", "me2", "m", "ME"} {
		label := "owner, DELETE " + word
		wantMessage(t, label, api.expect(t, label, owner, http.MethodDelete, "/workspaces/100/members/"+word, "", http.StatusBadRequest), "Invalid id")
	}
	if len(repo.calls) != 0 {
		t.Errorf("the bad ids still ran %v", repo.calls)
	}
}

// An id that is not a positive integer is 400 Invalid id: the workspace id on
// every member route, the member id on PATCH and DELETE. "me" is a member id
// only for DELETE, so PATCH …/members/me is a bad id too.
func TestMemberBadIDIs400(t *testing.T) {
	api := newMemberTestAPI(t, newFakeRepository(), newFakeMemberRepository())
	routes := []struct{ method, path string }{{http.MethodPatch, "/workspaces/100/members/me"}}
	for _, id := range []string{"abc", "0", "-1", "1.5"} {
		routes = append(routes, []struct{ method, path string }{
			{http.MethodGet, "/workspaces/" + id + "/members"},
			{http.MethodPatch, "/workspaces/" + id + "/members/1003"},
			{http.MethodDelete, "/workspaces/" + id + "/members/1003"},
			{http.MethodDelete, "/workspaces/" + id + "/members/me"},
			{http.MethodPatch, "/workspaces/100/members/" + id},
			{http.MethodDelete, "/workspaces/100/members/" + id},
		}...)
	}
	for _, r := range routes {
		label := r.method + " " + r.path
		wantMessage(t, label, api.expect(t, label, owner, r.method, r.path, `{"role":"editor"}`, http.StatusBadRequest), "Invalid id")
	}
}

// The binding refuses a role that is missing, empty, owner or anything but
// editor and member, naming the JSON field, and a body that is not JSON or
// whose role is not a string. No role changes.
func TestChangeRoleRefusesABadBody(t *testing.T) {
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"owner", `{"role":"owner"}`, "Validation failed", "role"},
		{"unknown role", `{"role":"admin"}`, "Validation failed", "role"},
		{"capitals", `{"role":"Editor"}`, "Validation failed", "role"},
		{"empty role", `{"role":""}`, "Validation failed", "role"},
		{"no role", `{}`, "Validation failed", "role"},
		{"role not a string", `{"role":1}`, "Invalid JSON body", ""},
		{"not JSON", `{"role":`, "Invalid JSON body", ""},
	} {
		repo := newFakeMemberRepository()
		api := newMemberTestAPI(t, newFakeRepository(), repo)
		body := api.expect(t, tt.label, owner, http.MethodPatch, "/workspaces/100/members/1003", tt.body, http.StatusBadRequest)
		var got response.Failure
		decode(t, body, &got)
		if got.Message != tt.message || (tt.field != "" && (len(got.Errors) != 1 || got.Errors[0].Field != tt.field)) {
			t.Errorf("%s: got %s, want %q about %q", tt.label, body, tt.message, tt.field)
		}
		if len(repo.calls) != 0 || repo.roleOf(memberRow) != RoleMember {
			t.Errorf("%s: the role changed anyway", tt.label)
		}
	}
}

// Each member route answers {"success": true, "data": ...} with 200: the list
// and the changed member with the agreed camelCase fields and no others, the
// two deletes with a message.
func TestMemberSuccessShapes(t *testing.T) {
	api := newMemberTestAPI(t, newFakeRepository(), newFakeMemberRepository())

	var list success[[]map[string]any]
	decode(t, api.expect(t, "list", member, http.MethodGet, "/workspaces/100/members", "", http.StatusOK), &list)
	if !list.Success || len(list.Data) != 3 {
		t.Errorf("list: got %+v, want success and 3 members", list)
	}
	for _, m := range list.Data {
		if !slices.Equal(keys(m), memberFields) {
			t.Errorf("list: got fields %v, want %v", keys(m), memberFields)
		}
	}

	var changed success[map[string]any]
	decode(t, api.expect(t, "change role", owner, http.MethodPatch, "/workspaces/100/members/1003", `{"role":"editor"}`, http.StatusOK), &changed)
	if !changed.Success || !slices.Equal(keys(changed.Data), memberFields) || changed.Data["role"] != "editor" {
		t.Errorf("change role: got %+v, want success and the member, now an editor", changed)
	}

	for _, c := range []struct {
		label, path string
		userID      int64
		message     string
	}{
		{"remove", "/workspaces/100/members/1002", owner, "Member removed"},
		{"leave", "/workspaces/100/members/me", member, "You left the workspace"},
	} {
		var got success[map[string]any]
		decode(t, api.expect(t, c.label, c.userID, http.MethodDelete, c.path, "", http.StatusOK), &got)
		if !got.Success || len(got.Data) != 1 || got.Data["message"] != c.message {
			t.Errorf("%s: got %+v, want success and the message %s", c.label, got, c.message)
		}
	}
}
