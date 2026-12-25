# Studya API

Studya is a study app. Users keep their study material in shared workspaces,
and the app will use AI to make questions, quizzes and flashcards from it.
This repository is the backend: a REST API in Go. The Nextudy frontend calls
it, so its answers keep the shapes that frontend expects.

What works now:

- Accounts: sign up and sign in with email and password or with Google,
  refresh the session, log out, and reset a forgotten password by email.
- Profile settings.
- Workspaces with three roles: owner, editor and member. The owner can
  change a member's role or remove them, and members can leave.
- Invites by email. An email that has an account joins at once; one that
  has none gets a link, which works for 7 days and only for that email.
- Workbenches in a workspace, each with up to 50 linked resources. The owner
  and editors create, rename and delete them and choose their resources;
  every member sees them.
- File uploads (the resources): PDF, PNG, JPG, WEBP, TXT and MD files, up to
  `MAX_UPLOAD_MB` each (20 MB by default) and 200 per workspace. A file's
  type is decided by its first bytes, which must match its extension. The
  owner and editors upload and delete files; every member sees the list.
  Deleting a file, or its whole workspace, deletes it from the disk too.
- Text extraction, in the background: a moment after an upload, the text of
  a PDF, TXT or MD file is saved as HTML, and its `extractionStatus` becomes
  `done`, or `failed` with a short reason (like "This file could not be
  read"). A PDF of scanned pages is `done` too, without text (`hasText`
  false): Gemini can still read it. Images have no text: they stay
  `skipped`. A PDF is read up to 500 pages and a file up to 1,000,000
  characters; a longer one is cut there. `GET /resources/:id/content` gives
  all this, with the HTML; while the file is `pending` or `processing`, the
  frontend asks again every 2–3 seconds.
- Gemini copies: with `GEMINI_API_KEY` set, every uploaded file is also sent
  to the Gemini Files API, which keeps it for 48 hours. The AI features of
  later days ask for a fresh copy before each prompt. Deleting a file, or its
  workspace, deletes its Gemini copy too. Without a key the server still
  runs and extracts the text; only the Gemini steps are skipped, and
  `aiReady` stays false.
- Resource groups: named sets of a workspace's files, like "Week 1". A file
  can be in many groups. The owner and editors make, rename and delete
  groups and choose their files; every member sees them. Deleting a group
  keeps its files.
- AI questions: `POST /questions` asks Gemini for questions from the files
  linked to a workbench (multiple choice, true/false and short answer; 10 by
  default, up to 20), saves them, and answers `{requested, created,
  questions}`. It reads at most 10 files, and waits until all of them are
  processed; files that failed are left out. Gemini gets the files
  themselves, never their extracted text, which would cost the same tokens
  twice. Every question the model writes is checked (`question.Normalize`):
  those that break a rule, or repeat a question of the workbench, are left
  out, and when too few are left, the model is asked once more for the
  missing ones. An answer that leaves nothing to save is a 502 that saves
  nothing. A generation may take up to 90 seconds. The owner and editors
  generate, edit and delete questions; every member lists them. To spare
  the free tier, each user may generate 10 times an hour, one generation per
  workbench runs at a time, and the server makes at most 3 AI calls at once.
- Regenerate one question: `POST /questions/:id/regenerate` asks Gemini for
  one new question from the workbench's files, and writes it over the old
  one in place: the id stays, so the quizzes that use the question keep it.
  The body is optional, `{instructions, type, difficulty}`; by default the
  new question keeps the old one's type, difficulty and language. It repeats
  neither the old question nor any other of the workbench. When the model's
  answer cannot be used, it is asked once more; still nothing usable is a
  502, and the old question stays as it was. An edit of the question made
  meanwhile wins (409). One regeneration per question runs at a time, and
  each user may regenerate 30 times an hour.
- PDF export: `GET /questions/export/pdf?workbenchId=&answers=` downloads a
  workbench's questions as an A4 PDF. `answers` is `end` (an answer key on
  pages of its own, the default), `inline` (each answer under its question)
  or `none`. At most 500 questions go in one PDF. The PDF embeds the font
  DejaVu Sans Condensed (`internal/pdfexport/fonts`, with its license), which
  has every Azerbaijani letter; an emoji prints as "?". The answer is the
  file itself (`Content-Disposition: attachment`), not JSON; errors are JSON
  as always. A plain download link sends no `Authorization` header, so the
  frontend must `fetch` the file with the token and save it as a blob. Every
  member may export, 30 times an hour.

The database already has the tables that later days will use: quizzes,
flashcards and chats.

Built with [Gin](https://gin-gonic.com), PostgreSQL ([pgx](https://github.com/jackc/pgx)
and [sqlc](https://sqlc.dev)), Redis (rate limits and revoked tokens) and
[goose](https://github.com/pressly/goose) for the migrations.

## Run it locally

You need Go 1.27 or newer and Docker. The commands are for Git Bash, Linux or
macOS. `make` needs GNU make; each step also shows the command without it.

1. Make your settings file, then put two random strings in
   `JWT_ACCESS_SECRET` and `JWT_REFRESH_SECRET` (the comments in it say how).
   For the Gemini steps, also put your API key from Google AI Studio (it
   starts with `AIza`) in `GEMINI_API_KEY`; without one, they are skipped.

   ```bash
   cp .env.example .env
   ```

   To check the key and `GEMINI_MODEL`, run the check command. It uploads a
   tiny text file to Gemini, asks the model one question about it, prints
   the answer ("Baku"), and deletes the file again: one upload and one
   question of the free tier's limits.

   ```bash
   go run ./cmd/aicheck
   ```

2. Start Postgres and Redis.

   ```bash
   make up
   # without make:
   docker compose up -d
   ```

3. Create the tables.

   ```bash
   make migrate-up
   # without make: load .env into the shell, then run goose
   set -a; . ./.env; set +a
   go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations postgres "$DATABASE_URL" up
   ```

4. Generate the database code, only after you change `queries/` or
   `migrations/`. sqlc writes `internal/db`: never edit it by hand.

   ```bash
   make sqlc
   # without make:
   docker run --rm -v "$PWD:/src" -w /src sqlc/sqlc:1.29.0 generate
   ```

   In Git Bash on Windows, write `MSYS_NO_PATHCONV=1` before `docker`, and
   `$(pwd -W)` instead of `$PWD`.

5. Start the API. It listens on `http://localhost:3000` (`PORT` in `.env`),
   and `GET /health` checks the database and Redis.

   ```bash
   make run
   # without make:
   go run ./cmd/api
   ```

6. Run the tests. `make test-db` also runs the tests on the real database
   (after steps 2 and 3). They roll back or delete the rows they make, so
   they leave your data alone.

   ```bash
   make test
   make test-db
   # without make:
   go test ./...
   set -a; . ./.env; set +a
   TEST_DATABASE_URL="$DATABASE_URL" go test -count=1 ./...
   ```

   No test talks to the real Gemini API, except two that you start on
   purpose, with `GEMINI_API_KEY` in the shell. Each uploads a tiny text
   file and deletes it again; the one in `internal/question` also asks the
   model for 3 questions about it, and checks that they all follow the
   rules. Together they use 2 uploads and 1 question of the free tier.

   ```bash
   set -a; . ./.env; set +a
   RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/ai/ ./internal/question/
   ```

## Routes

All paths but `/health` start with `/api/v1`. A protected route needs the
header `Authorization: Bearer <access token>`; sign up, sign in and refresh
give you the token. Every route but `GET /health` also counts against a global
limit of 100 requests per minute per IP.

| Method | Path | Access | Rate limit |
| --- | --- | --- | --- |
| GET | `/health` | public | none |
| POST | `/api/v1/auth/register` | public | 10 per hour per IP |
| POST | `/api/v1/auth/login` | public | 5 per minute per IP |
| POST | `/api/v1/auth/google` | public | 10 per minute per IP |
| POST | `/api/v1/auth/refresh` | public (needs the refresh token) | 30 per minute per IP |
| POST | `/api/v1/auth/forgot-password` | public | 3 per 15 minutes per IP |
| POST | `/api/v1/auth/reset-password` | public (needs the emailed token) | 10 per 15 minutes per IP |
| POST | `/api/v1/auth/logout` | protected | 300 per minute per user |
| GET | `/api/v1/auth/me` | protected | 300 per minute per user |
| GET | `/api/v1/settings/profile` | protected | 300 per minute per user |
| PATCH | `/api/v1/settings/profile` | protected | 300 per minute per user |
| POST | `/api/v1/workspaces` | protected | 300 per minute per user |
| GET | `/api/v1/workspaces` | protected | 300 per minute per user |
| GET | `/api/v1/workspaces/:id/overview` | protected | 300 per minute per user |
| PATCH | `/api/v1/workspaces/:id` | protected | 300 per minute per user |
| DELETE | `/api/v1/workspaces/:id` | protected | 300 per minute per user |
| GET | `/api/v1/workspaces/:id/members` | protected | 300 per minute per user |
| PATCH | `/api/v1/workspaces/:id/members/:memberId` | protected | 300 per minute per user |
| DELETE | `/api/v1/workspaces/:id/members/:memberId` | protected | 300 per minute per user |
| DELETE | `/api/v1/workspaces/:id/members/me` | protected | 300 per minute per user |
| POST | `/api/v1/workspaces/:id/invites` | protected | 300 per minute, and 20 per hour, per user |
| POST | `/api/v1/invites/accept` | protected | 300 per minute per user |
| POST | `/api/v1/workbenches` | protected | 300 per minute per user |
| GET | `/api/v1/workbenches?workspaceId=` | protected | 300 per minute per user |
| PATCH | `/api/v1/workbenches/:id` | protected | 300 per minute per user |
| DELETE | `/api/v1/workbenches/:id` | protected | 300 per minute per user |
| GET | `/api/v1/workbenches/:id/resources` | protected | 300 per minute per user |
| PUT | `/api/v1/workbenches/:id/resources` | protected | 300 per minute per user |
| POST | `/api/v1/resources/upload?workspaceId=` | protected | 300 per minute, and 30 per hour, per user |
| GET | `/api/v1/resources?workspaceId=` | protected | 300 per minute per user |
| GET | `/api/v1/resources/:id/content` | protected | 300 per minute per user |
| DELETE | `/api/v1/resources/:id` | protected | 300 per minute per user |
| POST | `/api/v1/resource-groups` | protected | 300 per minute per user |
| GET | `/api/v1/resource-groups?workspaceId=` | protected | 300 per minute per user |
| PATCH | `/api/v1/resource-groups/:id` | protected | 300 per minute per user |
| DELETE | `/api/v1/resource-groups/:id` | protected | 300 per minute per user |
| POST | `/api/v1/resource-groups/:id/resources/:resourceId` | protected | 300 per minute per user |
| DELETE | `/api/v1/resource-groups/:id/resources/:resourceId` | protected | 300 per minute per user |
| POST | `/api/v1/questions` | protected | 300 per minute, and 10 generations per hour, per user (counted only once its checks pass) |
| GET | `/api/v1/questions?workbenchId=` | protected | 300 per minute per user |
| PATCH | `/api/v1/questions/:id` | protected | 300 per minute per user |
| DELETE | `/api/v1/questions/:id` | protected | 300 per minute per user |
| POST | `/api/v1/questions/:id/regenerate` | protected | 300 per minute, and 30 regenerations per hour, per user (counted only once its checks pass) |
| GET | `/api/v1/questions/export/pdf?workbenchId=&answers=` | protected | 300 per minute, and 30 exports per hour, per user (counted only once the workbench has questions) |

An upload is sent as `multipart/form-data`, with the file in the form field
`file`. The server saves uploaded files in `UPLOAD_DIR` (`./uploads` by
default) and never serves that folder as it is.

Every answer has the same shape: `{"success": true, "data": ...}`, or for an
error `{"success": false, "statusCode": 404, "message": "...", ...}`.
