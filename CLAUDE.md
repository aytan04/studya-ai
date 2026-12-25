# Rules for working on this code

These two rules keep the workspaces apart: a user must never see or change
the rows of a workspace they are not in. Follow them for every new feature
(quizzes, flashcards, chat, …).

## Every new protected route goes in the isolation matrix

`internal/server/isolation_test.go` sends every protected route as five
users (W1's owner, editor and member, W2's owner, an outsider), with the ids
of both workspaces, and checks each answer. It also reads `router.Routes()`
and **fails when a protected route is not in its `matrix`**. So, with a new
route:

1. Add a `matrixRoute` to `matrix`: its name ("POST /api/v1/quizzes"), the
   permission it needs (`signedIn`, `view`, `edit` or `manage`), the thing
   its 404 names ("Quiz" for "Quiz not found"), the status of a success, and
   how to send it.
2. If the route works on a new kind of row, make that row for both
   workspaces in `(*world).fill`, and add its table to `snapshotQueries`
   (the check that a refused request changes nothing).
3. Run the test with the database: `make test-db`, or
   `TEST_DATABASE_URL=… go test -run TestIsolationMatrix ./internal/server/`.

A route that needs no sign-in goes on the test's `public` list instead, on
purpose.

## The child-row pattern

A route that names a row by its own id (`/questions/:id`, `/resources/:id`)
does not know the workspace, so it cannot call `Access.Require`. Instead
(see `workspace.CheckRole`):

1. One query finds the row **together with the caller's role**: it joins
   `workspace_members` on the row's `workspace_id` and the caller's user id
   (`GetWorkbenchForUser` in `queries/workbenches.sql` is the model). No row
   means that the row does not exist, or that the caller is not in its
   workspace. Both get the same 404, named after the row ("Question not
   found"), never "Workspace not found": so an outsider cannot learn that
   the id exists.
2. `workspace.CheckRole(role, permission)` answers 403 when the role may
   not.
3. The queries that then change the row check the role again in SQL.

A route that names two rows (a group and a resource, a workbench and its
files) also checks that both are in the same workspace. A row of another
workspace is a 400 or a 404, and nothing changes.
