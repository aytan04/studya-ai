# Studya API

[![CI](https://github.com/aytan04/studya-ai/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/aytan04/studya-ai/actions/workflows/ci.yml)

Studya is a study app. Users keep their study material in shared workspaces,
and the app uses AI to make questions, quizzes and flashcards from it.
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
  the free tier, each user may generate 10 times an hour (questions and
  flashcard sets together), one generation per workbench runs at a time,
  and the server makes at most 3 AI calls at once.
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
- Quizzes: `POST /quizzes` makes a quiz from questions of the workspace's
  workbenches, `{workspaceId, title, questionIds}`, in the order of the ids
  (1 to 100 of them, each once). It is one transaction: an id that is not a
  question of the workspace is a 400, and no quiz is made. `GET
  /quizzes/:id` gives the questions without their correct answers and
  explanations, which is what a student sees while answering;
  `?withAnswers=true` adds them, for the owner and editors only. The list,
  `GET /quizzes?workspaceId=`, shows each user their own attempts: how many,
  and their best percentage (null while there are none). Deleting a quiz
  deletes every member's attempts at it; its questions stay. The owner and
  editors make and delete quizzes; every member sees them. A member can
  also read the answers in the question bank (`GET /questions`) and in the
  PDF export: quizzes are for practice, not for exams.
- Quiz attempts: `POST /quizzes/:id/attempts` with `{answers: [{questionId,
  answer}]}` grades the answers and answers 201 with `{id, quizId, score,
  total, percentage, submittedAt, answers}`, each answer marked `isCorrect`,
  with the correct answer and the explanation. A question without an
  answer, or with an empty one, is skipped (`answered: false`) and wrong: a
  quiz may be handed in half done. The percentage is rounded half up (2 of
  3 is 67). An answer to a question that is not in the quiz, two answers to
  one question, and a quiz that lost all its questions are 400s, and save
  nothing. Every member may take a quiz, 60 times an hour.
- How answers are graded (`quiz.Grade`): a multiple-choice answer is the
  option's text; true/false takes true, false, doğru or yanlış in any case;
  a short answer is compared as text, without the AI, so case, spaces and
  punctuation do not count, and nor does ı against i ("BAKI" and "Baki" are
  right for "Bakı"). A mark between two digits counts as a space, so "3,14"
  is right for "3.14", but "314" is not. An answer in other words is wrong.
- Each answer of an attempt keeps a copy of its question (migration 00010),
  so an edit or a regeneration of the question, or its delete, never
  changes an old attempt: a deleted question shows with `questionId` null.
  `GET /quizzes/:id/attempts?limit=&offset=` lists attempts, newest first,
  20 to a page (at most 100): each member sees their own; with `all=true`
  the owner and editors see everyone's, with the users' names. `GET
  /quizzes/:id/attempts/:attemptId` gives one attempt with its graded
  answers: a member may see only their own (someone else's is 404 "Attempt
  not found"), the owner and editors anyone's.

- AI flashcards: `POST /flashcards/sets` asks Gemini for a set of flashcards
  from the files linked to a workbench (`workbenchId`), or from files of the
  workspace that the user chooses (`resourceIds`): exactly one of the two.
  The body is `{workspaceId, workbenchId or resourceIds, count, title,
  language, instructions}`; a set has 20 cards by default, 5 to 50. It reads
  at most 10 files, and waits until all of them are processed. Every card
  the model writes is checked (`flashcard.NormalizeCard`): its front has 3
  to 300 characters, its back 1 to 1000, and the two must differ. A card
  that breaks a rule, or repeats a front of the set, is left out: case and
  punctuation do not count, so "Əlaqə" and "əlaqə." are the same front.
  When too few cards are left, the model is asked once more for the missing
  ones; an answer that leaves nothing to save is a 502 that saves nothing.
  The set and its cards are saved in one transaction, and the answer is 201
  with `{requested, created, set}`. The title is the user's, else the
  model's, else "Flashcards" and the day in UTC ("Flashcards 2026-12-27"). A
  generation may take up to 90 seconds. The owner and editors generate;
  one generation per user and workspace runs at a time (409).
- Flashcard sets: `GET /flashcards/sets?workspaceId=` lists a workspace's
  sets, the last changed first, each with its `cardCount`, and `GET
  /flashcards/sets/:id` gives a set with its cards in order: every member
  may read them. The owner and editors change a set's title and description
  (`PATCH /flashcards/sets/:id`), and delete it with its cards. They also
  change cards: `PATCH /flashcards/cards/:id` changes the front, the back,
  or the place (`position`, from 0: the card moves there, the others keep
  their order, and a place past the end means the end); `DELETE
  /flashcards/cards/:id` deletes a card, and `POST
  /flashcards/sets/:id/cards` adds one by hand, at the end. The rules of the
  AI's cards hold for these too; besides, two cards of a set may not have
  the same front (409), and a set holds at most 200 cards (409). A change
  of a card counts as a change of its set, for the order of the list.
- Chats: `POST /chat` with `{workbenchId, title}` makes a chat in a
  workbench; any member may chat. The title is trimmed, and "New chat" when
  it is left out or empty. A user may have 100 chats in one workbench
  (409). A chat is private: only the user who made it lists it (`GET
  /chat?workbenchId=`, the last changed first, each with its
  `messageCount` and `lastMessageAt`), reads it, or deletes it with its
  messages (`DELETE /chat/:id`). For anyone else, the owner of the
  workspace too, it is 404, as for a chat that does not exist; so is the
  user's own chat once they have left the workspace. `GET /chat/:id` gives
  the chat with a page of its messages, oldest first: the newest 50
  (`limit`, up to 100) of those older than `before`, a message id, and
  `hasMore` when older ones are left. Each message has a `status`:
  "complete" for every message of the user, and for an AI answer that was
  fully written; an answer may also be "streaming" (being written, its
  `content` still empty), "failed" or "stopped". A failed one has an
  `errorCode` too: "rate_limited", "unavailable", "timeout",
  "invalid_output", "truncated", "not_configured", "interrupted" or
  "internal" (migration 00011). At startup the server marks the answers
  that the last server left "streaming" (it crashed, or was killed) as
  "failed", "interrupted": those older than two minutes at once, since the
  old server of a deploy may still be writing a younger one, and the rest
  two minutes later. The workspace overview counts only the user's own
  chats. The messages, and the AI's answers, go over the chat's WebSocket:
  see [The WebSocket](#the-websocket).
- Contact form: `POST /contact`, public, with `{name, email, subject,
  message, website}`. Each field is trimmed; the name, the email and the
  subject go on one line, and the limits count the trimmed text: the name
  1 to 100 characters, the email a valid address of at most 254, the subject
  1 to 200, the message 10 to 5000. The message is saved (`contact_messages`,
  migration 00012), the answer is 200 `{message: "Thanks! We will reply to
  your email soon."}`, and the email to `CONTACT_TO_EMAIL` goes out in the
  background, with the visitor's address as its Reply-To; the row then says
  `sent` or `failed`. `website` is a honeypot: the frontend must hide it
  from people (off the screen, not `type="hidden"`, with
  `autocomplete="off"`, `tabindex="-1"` and `aria-hidden="true"`), so that
  only bots fill it in. A message with it filled gets the same 200 and is
  dropped: nothing is saved or sent. The visitor gets no email: anyone can
  type any address into the form. 3 messages an hour per IP.
- Error tracking with [Sentry](https://sentry.io), when `SENTRY_DSN` is set
  (without it, nothing is sent). Sentry gets each panic with its stack, the
  cause of each 5xx answer (not the AI's rate limits and outages, nor the
  503s of `GET /health`, which an uptime checker asks every minute), panics
  in background work, emails that could not be sent (as warnings), and AI
  settings that Gemini refuses. A 4xx never goes. An event has the
  request's id, its route pattern (`/api/v1/quizzes/:id`, never the path
  with its ids), method and status, and the user's id only; the request's
  body, cookies, query string, `Authorization` and IP headers are taken out,
  and so is every email address and JWT in an error's text.
  `SENTRY_TRACES_SAMPLE_RATE` (0 by default) is the share of requests that
  Sentry also measures for performance.
- A Docker image of about 25 MB, which CI publishes as
  `ghcr.io/aytan04/studya`, and the whole stack in containers with one
  command: see [Run everything with Docker](#run-everything-with-docker) and
  [The image](#the-image). CI checks every push to `main` and every pull
  request: see [What CI checks](#what-ci-checks).

Built with [Gin](https://gin-gonic.com), PostgreSQL ([pgx](https://github.com/jackc/pgx)
and [sqlc](https://sqlc.dev)), Redis (rate limits and revoked tokens) and
[goose](https://github.com/pressly/goose) for the migrations.

## Run everything with Docker

The whole stack in containers, with one command: Postgres, Redis, the
migrations and the API. You need only Docker (and GNU make for `make`; each
step also shows the command without it).

1. Make your settings file, and put two random strings in
   `JWT_ACCESS_SECRET` and `JWT_REFRESH_SECRET`: the API does not start
   without them (the comments in the file say how to make them).

   ```bash
   cp .env.example .env
   ```

2. Build the image and start everything. The first time takes a few
   minutes, as Docker downloads the base images and compiles the code;
   after that, about a minute, or seconds when nothing changed. `--wait`
   returns once the API is healthy.

   ```bash
   make stack-up
   # without make:
   docker compose --profile app up -d --build --wait
   ```

3. Open `http://localhost:3000/swagger/index.html`: the docs of every
   route, where you can try them (see [API docs (Swagger)](#api-docs-swagger)).

What runs, and how:

- The API listens on `http://localhost:3000`, as `go run ./cmd/api` does:
  stop that one first, since both need port 3000. `docker compose ps` shows
  it "healthy" once `GET /health` answers.
- First the `migrate` service runs `/app/migrate up` once, and stops:
  `migrate-1 exited with code 0`. The API starts only after that, once
  Redis is healthy too.
- The API reads your `.env`, as `go run` does: the JWT secrets, your Gemini
  key and the rest. So with a real `GEMINI_API_KEY`, the AI features use
  Gemini here too; write `AI_PROVIDER=fake` in `.env` to work without it.
  `docker-compose.yml` sets five settings itself, over `.env`:
  `DATABASE_URL` and `REDIS_URL` name the `postgres` and `redis` containers
  (inside a container, `localhost` is the container itself), `PORT` is 3000,
  `UPLOAD_DIR` is `/data/uploads`, and `APP_ENV` is `development` unless
  `.env` says otherwise.
- Redis asks for a password: `REDIS_PASSWORD` of `.env` (`devpassword`
  when it is not set).
- It uses the same database as `go run` (the `pgdata` volume). The uploaded
  files go to a volume of their own, `uploads`: the files that `go run`
  saved in `./uploads` are not in it, so the container cannot open those.
  Both volumes stay when the containers stop or restart.
- `make stack-up` builds the image from your code each time, and names it
  with the version from git, which `GET /health` shows. Plain `docker
  compose --profile app up` builds it too, as version "dev".
- `make stack-logs` follows the logs, and `make stack-down` stops
  everything and removes the containers. The API then shuts down cleanly:
  compose gives it up to 60 seconds (`stop_grace_period`), as its shutdown
  may need about 45.

```bash
make stack-logs
make stack-down
# without make:
docker compose --profile app logs -f
docker compose --profile app down
```

Without `--profile app`, `docker compose down` removes only Postgres and
Redis, and leaves the API running without its database: `make down` stops
everything too. `docker compose --profile app down -v` also deletes the
volumes: your database and your uploaded files. To try the stack from an
empty state and keep them, give the empty one another project name. It
needs the same ports, so stop yours first:

```bash
docker compose --profile app down
docker compose -p studya-empty --profile app up -d --build --wait
# try it; then delete it, with its volumes, and start yours again:
docker compose -p studya-empty --profile app down -v
docker compose --profile app up -d --wait
```

## Run for development

To work on the code: Postgres and Redis run in Docker, and the API runs on
your machine with `go run`. In short: `make up`, `make migrate-up`, `make
run`. You need Go 1.27 or newer and Docker. The commands are for Git Bash,
Linux or macOS. `make` needs GNU make; each step also shows the command
without it.

1. Make your settings file, then put two random strings in
   `JWT_ACCESS_SECRET` and `JWT_REFRESH_SECRET` (the comments in it say how).
   For the Gemini steps, also put your API key from Google AI Studio (it
   starts with `AIza`) in `GEMINI_API_KEY`; without one, they are skipped.
   To work without Gemini at all, see [Working without Gemini](#working-without-gemini).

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

   For error tracking, put the DSN of your Sentry project (Settings → Client
   Keys (DSN)) in `SENTRY_DSN`; without one, nothing is sent. To check it,
   run the Sentry check: it sends one test error, "studya sentry check
   <time>", and says whether Sentry took it.

   ```bash
   go run ./cmd/sentrycheck
   ```

2. Start Postgres and Redis. Redis asks for a password: `REDIS_PASSWORD`,
   `devpassword` unless your shell or `.env` sets another; the `REDIS_URL`
   of `.env.example` has it (`redis://:devpassword@localhost:6379/0`).

   ```bash
   make up
   # without make:
   docker compose up -d
   ```

3. Create the tables. `cmd/migrate` has the migrations inside it (package
   `migrations`), reads `DATABASE_URL` from `.env`, and knows `up`, `down`
   (one step back), `status` and `version`.

   ```bash
   make migrate-up
   # without make:
   go run ./cmd/migrate up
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
   and `GET /health` checks the database and Redis, and says which version
   runs, with which `APP_ENV`. The docs of every route are at
   `http://localhost:3000/swagger/index.html`: see [API docs
   (Swagger)](#api-docs-swagger). Ctrl+C stops it
   cleanly: first it closes the WebSockets (code 1001) and waits up to 5
   seconds for them; then it waits up to 10 seconds each for the open
   requests, for the emails they started, and for the files being
   processed.

   ```bash
   make run
   # without make:
   go run ./cmd/api
   ```

   To build a binary, `make build` writes `bin/study`, with the version from
   git (the newest tag, or the commit), which `GET /health`, Sentry and
   Swagger show. A build without it, such as `go run`, is version "dev".

   ```bash
   make build
   # without make:
   go build -ldflags "-X main.version=$(git describe --tags --always)" -o bin/study ./cmd/api
   ```

6. Run the tests: see [Tests and checks](#tests-and-checks).

   ```bash
   make test
   # without make:
   GEMINI_API_KEY= SENTRY_DSN= go test ./...
   ```

## The image

CI builds the image on every pull request and every push to `main`, and on
`main` it publishes it to the GitHub Container Registry:
`ghcr.io/aytan04/studya`, tagged `latest` and `sha-` with the first 7
characters of the commit. On GitHub it is under the profile's Packages.

```bash
docker pull ghcr.io/aytan04/studya:latest
```

GitHub makes a new package private. If the pull asks you to log in, make
the package public (its page → Package settings → Change visibility), or
log in first with a personal access token that may read packages
(`read:packages`): `docker login ghcr.io -u <your GitHub name>`.

What is in it:

- Three programs in `/app`: `/app/studya`, the API, which the image
  starts; `/app/migrate`, the migrations (`cmd/migrate`: `up`, `down`,
  `status`, `version`); and `/app/healthcheck` (`cmd/healthcheck`), the
  image's health check, which asks `GET /health` on `PORT` and gives up
  after 3 seconds. Docker runs it every 2 seconds while the container
  starts, then every 30.
- About 25 MB compressed (what a pull downloads: the CONTENT SIZE of
  `docker images`), 73 MB unpacked. It is built on distroless static: no
  shell and no package manager, only CA certificates (for HTTPS to Gemini,
  Brevo, Sentry and Google), time zones and the user `nonroot`. The
  programs are static (`CGO_ENABLED=0`), without symbols and debug
  information (`-s -w`), and the API is without gin's MessagePack code
  (`-tags nomsgpack`): it reads only JSON and query strings.
- Everything the programs need is inside them: the migrations (package
  `migrations`, `go:embed`), the PDF fonts and the email templates. The
  image needs no file of the repository.
- It runs as user 65532 (`nonroot`), never as root. The programs and `/app`
  belong to root, so that user cannot change them; only `/data` is its own.
- No setting and no secret is in it: `docker build` only sees `go.mod`,
  `go.sum`, `cmd/`, `internal/` and `migrations/` (`.dockerignore`). Its
  labels name the repository, the version and the commit
  (`org.opencontainers.image.source`, `.version`, `.revision`).

The settings come from the environment (`.env.example` says what each one
is). The image's `APP_ENV` is `production`, so the server does not start
without these:

- `DATABASE_URL` and `REDIS_URL`;
- `JWT_ACCESS_SECRET` and `JWT_REFRESH_SECRET`: two different random
  strings of at least 32 characters;
- `ALLOWED_ORIGINS`: where the frontend runs, each one `https://…`;
- `BREVO_API_KEY`, `MAIL_FROM_EMAIL` and `CONTACT_TO_EMAIL`;
- `GOOGLE_CLIENT_ID` and `GEMINI_API_KEY`.

Set `FRONTEND_URL` too (the links in the emails point there), and, as they
fit, `TRUSTED_PROXIES` (behind a proxy: or every user gets the proxy's IP),
`SENTRY_DSN` and `COOKIE_DOMAIN`. `UPLOAD_DIR` is `/data/uploads`: mount a
volume there, or the files go with the container.

Run the migrations first, then the API:

```bash
docker run --rm -e DATABASE_URL="postgres://…" --entrypoint /app/migrate ghcr.io/aytan04/studya:latest up
docker run -d --name studya -p 3000:3000 --env-file production.env --read-only \
  -v studya-uploads:/data/uploads ghcr.io/aytan04/studya:latest
```

To build the image yourself, and to see its size:

```bash
make docker-build
make docker-size
# without make:
docker build --build-arg VERSION=$(git describe --tags --always) --build-arg REVISION=$(git rev-parse HEAD) -t studya:local .
docker image ls studya:local
```

## API docs (Swagger)

In development, `/swagger/index.html` shows every route, with its
parameters, bodies and answers, and lets you try it: press Authorize and
paste `Bearer <access token>` (from `POST /api/v1/auth/login`). Swagger UI
remembers it when the page reloads. `SWAGGER_ENABLED` turns it on or off:
left out or empty, it is on when `APP_ENV=development` and off anywhere
else, since it shows the whole API to anyone. The chat's WebSocket is not
in it: see [The WebSocket](#the-websocket).

[swag](https://github.com/swaggo/swag) makes the docs from the comment
above each handler, and from the general info above `main` in
`cmd/api/main.go`, into `internal/docs`, which is committed. After you change
such a comment, or add a route, make them again:

```bash
make swagger
# without make:
go run github.com/swaggo/swag/cmd/swag@v1.16.6 init -g cmd/api/main.go -d ./ -o internal/docs --outputTypes go,json
```

A test fails when the docs miss a route of the router, name one that is
gone, or ask for a token on a route that needs none (or the other way
round): `go test ./internal/server -run TestTheDocs`.

## Working without Gemini

With `AI_PROVIDER=fake`, the AI features answer without Gemini, for free: so
you can build and try the frontend without using the free tier's quota.

```bash
make run AI_PROVIDER=fake
# without make:
AI_PROVIDER=fake go run ./cmd/api
```

- At startup the server warns: `!!! AI_PROVIDER=fake: EVERY AI ANSWER IS
  MADE UP, and no file goes to Gemini. …`.
- An upload gets a made-up copy, so `aiReady` becomes true; no file leaves
  the server. The log says "a resource's AI copy is made".
- `POST /questions` answers after about a second, with made-up questions
  about cells: as many as asked, of the types and the difficulty asked, and
  none that the workbench has already. `POST /questions/:id/regenerate`
  works the same way.
- `POST /flashcards/sets` answers after about a second too, with as many
  made-up cards about cells as asked, and the title "Cell biology basics".
- A streamed answer (the chat) is "This is a fake tutor answer about your
  materials.", a word every 50 ms.
- The questions and the cards are not about your files: they come from
  small banks in `internal/ai/fakeai`.
- With `APP_ENV=production` the server refuses to start: `load config:
  AI_PROVIDER=fake makes up the AI's answers: it is for development, and
  refused when APP_ENV=production`.

With the default `AI_PROVIDER=gemini` and no `GEMINI_API_KEY`, the server
runs too, and extracts the text of the files; the AI routes then answer 503
"AI is not configured on this server.".

## Tests and checks

Each check has a make target, and the command to run without make (in Git
Bash, from the repo folder). The ones that need the database need steps 2
and 3 of [Run for development](#run-for-development) first; for their commands without
make, load `.env` into the shell once: `set -a; . ./.env; set +a`.

make reads `.env`, and a variable set there wins over one that you type
before `make`: `APP_ENV=production make run` still runs with the `APP_ENV`
of `.env`. Write the variable after the target instead:
`make run APP_ENV=production`.

### Tests

`make test` runs every test; the ones that need the database or the real
Redis skip. `make test-db` runs them all, on the database
(`TEST_DATABASE_URL`, which it sets to `DATABASE_URL`) and on Redis
(`TEST_REDIS_URL`, set to `REDIS_URL`). Both empty `GEMINI_API_KEY` and
`SENTRY_DSN`, so no test calls the real Gemini API or can send to your Sentry
project. The tests roll back or delete the rows they make, and delete the
Redis keys they make, so they leave your data alone.

Most tests use miniredis, a Redis inside the test. Five use the real one, for
what only it can show, its commands and Lua scripts as Redis runs them: the
rate limiter, the token blocklist, the reset links, the AI lock and the
WebSocket tickets (`go test -run OnRealRedis ./...`).

```bash
make test
make test-db
# without make:
GEMINI_API_KEY= SENTRY_DSN= go test ./...
TEST_DATABASE_URL="$DATABASE_URL" TEST_REDIS_URL="$REDIS_URL" GEMINI_API_KEY= SENTRY_DSN= go test -count=1 ./...
```

Four tests do call the real Gemini API, when you start them on purpose
with `GEMINI_API_KEY` in the shell. Three of them upload a tiny text file
and delete it again. The one in `internal/question` also asks the model for
3 questions about it, and the one in `internal/flashcard` for 5 flashcards;
each checks that all the model wrote follows the rules. The one in
`internal/chat` asks the tutor "Say hello in one word", without a file, and
checks that the answer streams and is saved. Together they use 3 uploads
and 3 calls of the model, from the free tier.

```bash
RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/ai/ ./internal/question/ ./internal/flashcard/ ./internal/chat/
```

### The race detector

`go test -race` needs cgo and a C compiler, which Windows often lacks. So
`make test-race` runs the tests in the `golang` Docker image, on the compose
network, against the compose Postgres and Redis. The first run downloads the modules
and takes a few minutes; the volumes `studya-gomod` and `studya-gobuild`
keep them for the next runs (`docker volume rm studya-gomod studya-gobuild`
deletes them).

```bash
make test-race
# without make:
MSYS_NO_PATHCONV=1 docker run --rm --network studya_default -v "$(pwd -W):/src" -w /src \
  -v studya-gomod:/go/pkg/mod -v studya-gobuild:/root/.cache/go-build \
  -e TEST_DATABASE_URL="postgres://study:study@postgres:5432/study?sslmode=disable" \
  -e TEST_REDIS_URL="redis://:devpassword@redis:6379/0" -e GEMINI_API_KEY= \
  golang:1.27.5 go test -race -count=1 ./...
```

The network is named after the repo's folder: `studya_default` for a folder
named `studya`. If yours has another name, `docker network ls` shows it:
`make test-race COMPOSE_NETWORK=<name>`.

### Fuzz tests

The code that reads input from outside has fuzz tests (`Fuzz…`), which `go
test` runs on their seed inputs. `make fuzz` feeds each one random input for
10 seconds (`make fuzz FUZZTIME=1m` for longer). An input that fails is saved
in that package's `testdata/fuzz` folder: commit it, and `go test` runs it
from then on.

```bash
make fuzz
# without make:
go test -run='^$' -fuzz='^FuzzNormalize$' -fuzztime=10s ./internal/question
go test -run='^$' -fuzz='^FuzzContentDisposition$' -fuzztime=10s ./internal/question
go test -run='^$' -fuzz='^FuzzDetectType$' -fuzztime=10s ./internal/resource
go test -run='^$' -fuzz='^FuzzResetToken$' -fuzztime=10s ./internal/auth
go test -run='^$' -fuzz='^FuzzAcceptToken$' -fuzztime=10s ./internal/invite
go test -run='^$' -fuzz='^FuzzFromPDF$' -fuzztime=10s ./internal/extract
go test -run='^$' -fuzz='^FuzzGrade$' -fuzztime=10s ./internal/quiz
go test -run='^$' -fuzz='^FuzzClean$' -fuzztime=10s ./internal/contact
```

### Coverage

`make cover` runs all tests on the database and writes `coverage.out` and
`coverage.html`: open the HTML file in a browser to see each file, with what
ran in green and the rest in red. It counts, in every package, what every
test runs (`-coverpkg`): code that only the router tests reach counts too.
`go test -cover ./...` gives the number of each package's own tests instead.

```bash
make cover
# without make:
TEST_DATABASE_URL="$DATABASE_URL" GEMINI_API_KEY= SENTRY_DSN= go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -html=coverage.out -o coverage.html
```

### Lint

`make lint` runs golangci-lint with `.golangci.yml`: errcheck, govet,
staticcheck, ineffassign, unused and gosec. A `//nolint` comment in the code
always says why. golangci-lint is a tool, not a dependency of the module:
`go run` builds the pinned version with your Go, and the first run
downloads it.

```bash
make lint
# without make:
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./...
```

### Vulnerabilities

`make vuln` runs govulncheck. It knows the published vulnerabilities of Go
and of every module, and fails when this code calls, or may call, a
vulnerable function: the fix is usually a newer version of the module it
names (`go get <module>@<version>`, then `go mod tidy`). A new vulnerability
can make it fail one day without any change of ours.

```bash
make vuln
# without make:
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

### Migrations up and down

The tests of `cmd/migrate` (`make test-db`) run every migration up, down to
0 and up again, on a throwaway database that they make beside
`TEST_DATABASE_URL` and drop at the end: each migration's Down must undo its
Up. They also start two migrates at once on an empty database, and check
that the advisory lock makes them take turns: one runs every migration, the
other finds nothing left to do.

`make migrate-cycle` does the same up, down and up with the goose tool, on
a throwaway database that it makes in the compose Postgres and drops at the
end. Never do this on `DATABASE_URL`: down to 0 drops every table.

```bash
make migrate-cycle
# without make:
docker compose exec -T postgres psql -U study -d study -c "DROP DATABASE IF EXISTS studya_migrate_cycle" -c "CREATE DATABASE studya_migrate_cycle"
CYCLE_URL="postgres://study:study@localhost:5432/studya_migrate_cycle?sslmode=disable"
go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir migrations postgres "$CYCLE_URL" up
go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir migrations postgres "$CYCLE_URL" down-to 0
go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir migrations postgres "$CYCLE_URL" up
docker compose exec -T postgres psql -U study -d study -c "DROP DATABASE studya_migrate_cycle"
```

### Generated code

`make sqlc-check` fails when `internal/db` is not what sqlc makes from
`migrations/` and `queries/`, as after a query change without `make sqlc`.
It changes no file.

```bash
make sqlc-check
# without make:
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src" -w /src sqlc/sqlc:1.29.0 diff
```

`make swagger-check` makes the Swagger docs again, and fails when
`internal/docs` is then not what git has: a comment changed without `make
swagger`, or its new files are not committed.

```bash
make swagger-check
# without make:
go run github.com/swaggo/swag/cmd/swag@v1.16.6 init -g cmd/api/main.go -d ./ -o internal/docs --outputTypes go,json
git diff --exit-code -- internal/docs
git status --short -- internal/docs   # must print nothing
```

## What CI checks

GitHub Actions runs `.github/workflows/ci.yml` on every push to `main`, on
every pull request, and by hand (Actions → CI → Run workflow). A branch
that is only pushed is not checked: open its pull request. A new push stops
the older run of the same pull request, but never a run of `main`, so that
every commit of `main` gets its image. The badge at the top shows the last
run of `main`.

| Job | What it checks | The same on your machine |
|---|---|---|
| lint | golangci-lint (`.golangci.yml`), gofmt, and that `go.mod` and `go.sum` are tidy | `make lint`; `gofmt -l .` prints nothing; `go mod tidy -diff` |
| test | on a Postgres 17 and a Redis 8 of its own: `cmd/migrate up`, `go vet`, then every test, with the race detector and coverage; `coverage.out` is kept as an artifact for 14 days | `make migrate-up`, `make test-race` |
| generated | `internal/db` and `internal/docs` are what sqlc and swag make: it fails when a query or a handler's comment changed without `make sqlc` or `make swagger` | `make sqlc-check`, `make swagger-check` |
| security | govulncheck | `make vuln` |
| docker | once the four others pass: builds the image; fails when it is over 40 MB compressed or does not run as `nonroot`; scans it with Trivy, which fails on a CRITICAL or HIGH vulnerability that has a fix; starts the whole stack and runs `.github/scripts/check-stack.sh`. On `main` only, it then pushes the image to `ghcr.io/aytan04/studya` | `make stack-up`, `make docker-size` |

- The jobs' token can only read the repository. Only the docker job may
  write packages, for the push; on a pull request it only builds and
  checks.
- CI needs no secret of yours: the docker job makes its own JWT secrets
  and uses `AI_PROVIDER=fake`, and the push uses the job's own
  `GITHUB_TOKEN`. No test calls Gemini there: there is no `GEMINI_API_KEY`.
- `check-stack.sh` uses the API as a user would: `GET /health` (with the
  build's version), sign up, a new workspace, a text file upload, and then
  its text, once extracted. It needs curl and jq.
- Trivy runs from its Docker image, pinned by digest, on a saved copy of
  the image: it gets neither the Docker socket nor a token. The tags of
  `aquasecurity/trivy-action` were moved to code that stole secrets in
  March 2026, so that action is not used.
- The actions are pinned to their major versions (`actions/checkout@v7`,
  `actions/setup-go@v7`, `golangci/golangci-lint-action@v10`,
  `actions/upload-artifact@v7`, `docker/setup-buildx-action@v4`,
  `docker/build-push-action@v7`, `docker/login-action@v4`); for the most
  safety, pin each one to a full commit SHA. The tools are pinned to exact
  versions. A new Go version goes in three places: the `go` line of
  `go.mod`, the `FROM golang:` line of the `Dockerfile`, and `GO_IMAGE` in
  the `Makefile`.

`.github/workflows/fuzz.yml` gives every fuzz test 30 seconds of random
input every Monday, and by hand (Actions → Fuzz → Run workflow). A failing
input is kept as the artifact `fuzz-inputs`: put its folders in the
repository, fix the bug, and commit them (see [Fuzz tests](#fuzz-tests)).

`.github/dependabot.yml` has Dependabot open pull requests every week for
newer Go modules, actions and Docker images, grouped so that a week brings
only a few. A new Go minor version and a new Postgres major version are
left for you to do by hand: Go goes in three places, and Postgres needs a
dump and a restore of the `pgdata` volume.

## Writing tests

The helpers that the tests share are in two packages:

- `internal/testutil`: the test database, factories that put rows in it,
  helpers that send a request to a router and check the answer, and
  `GoroutineCheck`, which fails a test that leaves goroutines running.
  Every test can use it.
- `internal/server/servertest`: the real router (`server.NewRouter`), built
  as `cmd/api` builds it, with fakes for what is outside the app: miniredis
  for Redis, the `aitest` fakes for Gemini and the AI model, a mailbox that
  keeps the emails, and a fake Google sign-in. The rate limits are off
  unless the test turns them on. For a WebSocket, `srv.URL(t)` starts a
  real HTTP server on the router, and `srv.Socket(t, "?ticket=…", nil)`
  opens a socket on it; `srv.Hub` holds the open sockets, and they are
  closed when the test ends. It imports every feature package, so only
  external test packages (`package workspace_test`) can use it.

Every new protected route must be added to the isolation matrix,
`internal/server/isolation_test.go`, or that test fails: see `CLAUDE.md`,
which also explains the child-row pattern that keeps workspaces apart.

A test uses the database in one of two ways. Both skip the test without
`TEST_DATABASE_URL`.

| | `testutil.Tx(t)` | `testutil.DB(t)` |
|---|---|---|
| What it is | one transaction, rolled back when the test ends | the pool: what the test does is committed |
| Use it for | queries and repositories | the real router, requests at the same moment, "a failure undoes it all" |
| What it leaves | nothing | nothing: the users that `testutil.NewUser` made are deleted when the test ends, and the rest goes with them |

In a `Tx`, a savepoint would also undo a statement that wrongly ran outside
the code's own transaction, and hide that bug: so a test of "the second
insert fails, so the first is undone" uses `DB`.

A test through the real router:

```go
func TestCreateWorkspace(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	owner, token := srv.User(t) // deleted when the test ends
	res := testutil.Do(t, srv, http.MethodPost, "/api/v1/workspaces", token, `{"name":"Biology"}`)
	ws := testutil.Data[workspace.WorkspaceResponse](t, testutil.MustStatus(t, res, http.StatusCreated))
	if ws.OwnerID != owner.ID {
		t.Errorf("got %+v, want the owner %d", ws, owner.ID)
	}
}
```

The factories (`NewUser`, `NewWorkspace`, `AddMember`, `NewWorkbench`,
`NewResource`, `NewQuestion`, `NewQuiz`, `NewAttempt`, `NewAttemptAnswer`,
`NewFlashcardSet`, `NewFlashcard`, `NewChat`, `NewMessage`) take a `Tx` or
the pool, and return the row they inserted. A function as the last argument
may change the row first:

```go
tx := testutil.Tx(t)
ana := testutil.NewUser(t, tx, func(u *db.User) { u.Name = "Ana" })
ws := testutil.NewWorkspace(t, tx, ana.ID)
testutil.AddMember(t, tx, ws.ID, testutil.NewUser(t, tx).ID, "editor")
```

The test database may be your own (`make test-db` uses `DATABASE_URL`), and
the tests of other packages run at the same time: a test never counts or
changes rows that it did not make.

A test that is killed (a timeout, Ctrl+C) skips its cleanup, and may leave
its users behind. Their emails start with `integration-` or `checklist-` and
end with `@example.com`. This deletes them, and all that hangs off them:

```bash
docker compose exec -T postgres psql -U study -d study -c \
  "DELETE FROM users WHERE email LIKE 'integration-%@example.com' OR email LIKE 'checklist-%@example.com'"
```

## Routes

All paths but `/health`, the WebSocket (`/chat`) and the docs (`/swagger`)
start with `/api/v1`.
A protected route needs the header `Authorization: Bearer <access token>`;
sign up, sign in and refresh give you the token. Every route but `GET /health` also counts against a global
limit of 100 requests per minute per IP.

"Who" says who may call a route. A route of a workspace answers 404 to a
user who is not in the workspace, and 403 to a member whose role may not:

- public: anyone, signed in or not;
- signed in: any signed-in user (the route names no workspace);
- member: any member of the workspace: the owner, an editor or a member;
- editor: the owner or an editor;
- owner: the owner only;
- the chat's user: only the user who made the chat, while they are a
  member; anyone else gets 404, even the owner of its workspace;
- a ticket or a token: the WebSocket signs its user in by itself, after
  the upgrade, and closes with 4401 when that fails (see
  [The WebSocket](#the-websocket)).

Besides the tests that "Tests" lists (under `internal/`),
`server/router_test.go` checks that every route exists, and
`server/isolation_test.go` sends every protected route as five users.

| Method | Path | Who | Rate limit | Tests |
| --- | --- | --- | --- | --- |
| GET | `/health` | public | none | `server/router_test` |
| POST | `/api/v1/auth/register` | public | 10 per hour per IP | `auth/handler_test`, `auth/cookie_test` |
| POST | `/api/v1/auth/login` | public | 5 per minute per IP | `auth/handler_test`, `server/security_test` |
| POST | `/api/v1/auth/google` | public | 10 per minute per IP | `auth/handler_test`, `auth/google_test` |
| POST | `/api/v1/auth/refresh` | public (needs the refresh token) | 30 per minute per IP | `auth/handler_test`, `server/security_test` |
| POST | `/api/v1/auth/forgot-password` | public | 3 per 15 minutes per IP | `auth/handler_test`, `server/shutdown_test` |
| POST | `/api/v1/auth/reset-password` | public (needs the emailed token) | 10 per 15 minutes per IP | `auth/handler_test`, `auth/reset_test` |
| POST | `/api/v1/auth/logout` | signed in | 300 per minute per user | `auth/handler_test`, `server/security_test` |
| GET | `/api/v1/auth/me` | signed in | 300 per minute per user | `auth/handler_test`, `server/security_test` |
| GET | `/api/v1/settings/profile` | signed in | 300 per minute per user | `settings/handler_test` |
| PATCH | `/api/v1/settings/profile` | signed in | 300 per minute per user | `settings/handler_test` |
| POST | `/api/v1/workspaces` | signed in | 300 per minute per user | `workspace/handler_test`, `workspace/integration_test` |
| GET | `/api/v1/workspaces` | signed in (their own) | 300 per minute per user | `workspace/handler_test`, `workspace/integration_test` |
| GET | `/api/v1/workspaces/:id/overview` | member | 300 per minute per user | `workspace/handler_test`, `workspace/integration_test` |
| PATCH | `/api/v1/workspaces/:id` | editor | 300 per minute per user | `workspace/handler_test` |
| DELETE | `/api/v1/workspaces/:id` | owner | 300 per minute per user | `workspace/handler_test`, `server/checklist_test`, `server/processing_test` |
| GET | `/api/v1/workspaces/:id/members` | member | 300 per minute per user | `workspace/members_handler_test`, `workspace/members_integration_test` |
| PATCH | `/api/v1/workspaces/:id/members/:memberId` | owner | 300 per minute per user | `workspace/members_handler_test` |
| DELETE | `/api/v1/workspaces/:id/members/:memberId` | owner | 300 per minute per user | `workspace/members_handler_test` |
| DELETE | `/api/v1/workspaces/:id/members/me` | member, but not the owner | 300 per minute per user | `workspace/members_handler_test` |
| POST | `/api/v1/workspaces/:id/invites` | owner | 300 per minute, and 20 per hour, per user | `invite/handler_test`, `invite/integration_test`, `server/invite_limit_test`, `server/shutdown_test` |
| POST | `/api/v1/invites/accept` | signed in, with the invited email | 300 per minute per user | `invite/handler_test`, `invite/integration_test` |
| POST | `/api/v1/workbenches` | editor | 300 per minute per user | `workbench/handler_test`, `workbench/integration_test`, `workbench/roles_test` |
| GET | `/api/v1/workbenches?workspaceId=` | member | 300 per minute per user | `workbench/handler_test`, `workbench/integration_test`, `workbench/roles_test` |
| PATCH | `/api/v1/workbenches/:id` | editor | 300 per minute per user | `workbench/handler_test` |
| DELETE | `/api/v1/workbenches/:id` | editor | 300 per minute per user | `workbench/handler_test`, `workbench/integration_test` |
| GET | `/api/v1/workbenches/:id/resources` | member | 300 per minute per user | `workbench/handler_test` |
| PUT | `/api/v1/workbenches/:id/resources` | editor | 300 per minute per user | `workbench/handler_test`, `workbench/integration_test` |
| POST | `/api/v1/resources/upload?workspaceId=` | editor | 300 per minute, and 30 per hour, per user | `resource/handler_test`, `server/upload_limit_test`, `server/security_test`, `server/checklist_test` |
| GET | `/api/v1/resources?workspaceId=` | member | 300 per minute per user | `resource/handler_test`, `resource/integration_test`, `resource/roles_test` |
| GET | `/api/v1/resources/:id/content` | member | 300 per minute per user | `resource/handler_test`, `server/processing_test` |
| DELETE | `/api/v1/resources/:id` | editor | 300 per minute per user | `resource/handler_test`, `resource/roles_test`, `server/checklist_test` |
| POST | `/api/v1/resource-groups` | editor | 300 per minute per user | `resourcegroup/handler_test`, `resourcegroup/integration_test`, `resourcegroup/roles_test` |
| GET | `/api/v1/resource-groups?workspaceId=` | member | 300 per minute per user | `resourcegroup/handler_test`, `resourcegroup/integration_test`, `resourcegroup/roles_test` |
| PATCH | `/api/v1/resource-groups/:id` | editor | 300 per minute per user | `resourcegroup/handler_test` |
| DELETE | `/api/v1/resource-groups/:id` | editor | 300 per minute per user | `resourcegroup/handler_test` |
| POST | `/api/v1/resource-groups/:id/resources/:resourceId` | editor | 300 per minute per user | `resourcegroup/handler_test`, `server/checklist_test` |
| DELETE | `/api/v1/resource-groups/:id/resources/:resourceId` | editor | 300 per minute per user | `resourcegroup/handler_test` |
| POST | `/api/v1/questions` | editor | 300 per minute, and 10 AI generations per hour per user, shared with `POST /flashcards/sets` (counted only once its checks pass) | `question/handler_test`, `server/questions_test` |
| GET | `/api/v1/questions?workbenchId=` | member | 300 per minute per user | `question/handler_test` |
| PATCH | `/api/v1/questions/:id` | editor | 300 per minute per user | `question/handler_test`, `server/questions_test` |
| DELETE | `/api/v1/questions/:id` | editor | 300 per minute per user | `question/handler_test`, `server/questions_test` |
| POST | `/api/v1/questions/:id/regenerate` | editor | 300 per minute, and 30 regenerations per hour, per user (counted only once its checks pass) | `question/handler_test`, `server/regenerate_export_test` |
| GET | `/api/v1/questions/export/pdf?workbenchId=&answers=` | member | 300 per minute, and 30 exports per hour, per user (counted only once the workbench has questions) | `question/handler_test`, `server/regenerate_export_test` |
| POST | `/api/v1/quizzes` | editor | 300 per minute per user | `quiz/handler_test`, `quiz/queries_test`, `server/quizzes_test` |
| GET | `/api/v1/quizzes?workspaceId=` | member | 300 per minute per user | `quiz/handler_test`, `quiz/queries_test`, `server/quizzes_test` |
| GET | `/api/v1/quizzes/:id?withAnswers=` | member (`withAnswers=true`: editor) | 300 per minute per user | `quiz/handler_test`, `server/quizzes_test` |
| DELETE | `/api/v1/quizzes/:id` | editor | 300 per minute per user | `quiz/handler_test`, `quiz/queries_test`, `server/quizzes_test` |
| POST | `/api/v1/quizzes/:id/attempts` | member | 300 per minute, and 60 attempts per hour, per user (counted only once the quiz is found) | `quiz/attempt_test`, `quiz/handler_test`, `quiz/queries_test`, `server/attempts_test` |
| GET | `/api/v1/quizzes/:id/attempts?all=&limit=&offset=` | member: their own (`all=true`: editor) | 300 per minute per user | `quiz/attempt_test`, `quiz/handler_test`, `quiz/queries_test`, `server/attempts_test` |
| GET | `/api/v1/quizzes/:id/attempts/:attemptId` | member: their own (anyone's: editor) | 300 per minute per user | `quiz/attempt_test`, `quiz/handler_test`, `quiz/queries_test`, `server/attempts_test` |
| POST | `/api/v1/flashcards/sets` | editor | 300 per minute, and 10 AI generations per hour per user, shared with `POST /questions` (counted only once its checks pass) | `flashcard/service_test`, `flashcard/handler_test`, `server/flashcards_test` |
| GET | `/api/v1/flashcards/sets?workspaceId=` | member | 300 per minute per user | `flashcard/handler_test`, `flashcard/queries_test`, `server/flashcards_test` |
| GET | `/api/v1/flashcards/sets/:id` | member | 300 per minute per user | `flashcard/handler_test`, `server/flashcards_test` |
| PATCH | `/api/v1/flashcards/sets/:id` | editor | 300 per minute per user | `flashcard/service_test`, `flashcard/handler_test`, `server/flashcards_test` |
| DELETE | `/api/v1/flashcards/sets/:id` | editor | 300 per minute per user | `flashcard/handler_test`, `flashcard/queries_test`, `server/flashcards_test` |
| POST | `/api/v1/flashcards/sets/:id/cards` | editor | 300 per minute per user | `flashcard/service_test`, `flashcard/handler_test`, `flashcard/queries_test`, `server/flashcards_test` |
| PATCH | `/api/v1/flashcards/cards/:id` | editor | 300 per minute per user | `flashcard/service_test`, `flashcard/handler_test`, `flashcard/queries_test`, `server/flashcards_test` |
| DELETE | `/api/v1/flashcards/cards/:id` | editor | 300 per minute per user | `flashcard/service_test`, `flashcard/handler_test`, `flashcard/queries_test` |
| POST | `/api/v1/chat` | member | 300 per minute per user | `chat/service_test`, `chat/handler_test`, `chat/queries_test`, `server/chat_test` |
| GET | `/api/v1/chat?workbenchId=` | member (their own chats) | 300 per minute per user | `chat/service_test`, `chat/handler_test`, `chat/queries_test`, `server/chat_test` |
| GET | `/api/v1/chat/:id?before=&limit=` | the chat's user | 300 per minute per user | `chat/service_test`, `chat/handler_test`, `chat/queries_test`, `server/chat_test` |
| DELETE | `/api/v1/chat/:id` | the chat's user | 300 per minute per user | `chat/service_test`, `chat/handler_test`, `chat/queries_test`, `server/chat_test` |
| POST | `/api/v1/chat/ws-ticket` | signed in | 300 per minute, and 30 tickets per minute, per user | `ws/ticket_test`, `ws/socket_test`, `server/socket_test` |
| GET | `/chat` (the WebSocket) | a ticket or a token | 30 per minute per IP; its AI messages 30 per hour per user ("ai-chat") | `ws/socket_test`, `ws/message_test`, `ws/work_test`, `chat/tutor_test`, `server/socket_test`, `server/chat_ai_test` |
| POST | `/api/v1/contact` | public | 3 per hour per IP | `contact/handler_test`, `contact/service_test`, `contact/dto_test`, `contact/repository_test`, `server/contact_test`, `server/shutdown_test` |

An upload is sent as `multipart/form-data`, with the file in the form field
`file`. The server saves uploaded files in `UPLOAD_DIR` (`./uploads` by
default) and never serves that folder as it is.

Every answer has the same shape: `{"success": true, "data": ...}`, or for an
error `{"success": false, "statusCode": 404, "message": "...", ...}`.

## The WebSocket

The chat's messages, and the AI's answers, go over a WebSocket at
`ws://localhost:3000/chat` (`wss://` behind HTTPS), outside `/api/v1`. It is
a plain WebSocket, not Socket.IO: a browser opens it with its own
`WebSocket`. On it a student asks the AI tutor about the files of a
workbench, and the answer comes back a piece at a time, as the AI writes
it: see [The chat](#the-chat).

### Signing in

A browser cannot send an `Authorization` header on a WebSocket. A token in
the URL would end up in proxy logs and in the browser's history, so the
socket takes no `?token=`. Instead:

1. The page calls `POST /api/v1/chat/ws-ticket` with its access token, as
   for any route. The answer is `{"ticket": "…", "expiresIn": 30}`.
2. Within 30 seconds, it opens `wss://host/chat?ticket=<ticket>`. A ticket
   opens one socket only: Redis deletes it when it is used. Redis keeps only
   the ticket's SHA-256, never the ticket.

A client that can send headers (a test, a mobile app) may send
`Authorization: Bearer <access token>` on the handshake instead. When both
come, the ticket counts.

The socket stays signed in as the access token's user until that token
expires (4401 "token expired") or a logout revokes it (4401 "logged out").
The socket asks for a logout every `WS_SESSION_CHECK` (60 seconds by
default), so it closes within that time after one.

The handshake checks, in this order:

1. The `Origin`: a page of another site gets 403, and no socket. It must be
   in `ALLOWED_ORIGINS`, or be the API's own host. A client without an
   `Origin` (not a browser) may connect.
2. The limit of 30 handshakes per minute per IP: 429.
3. After the upgrade, the ticket or the token: when it is missing, wrong,
   used or expired, the socket closes at once with 4401 "unauthorized".
   This check comes after the upgrade because a browser cannot read the
   status of a failed handshake, only "connection failed", but it can read
   a close code.
4. The number of sockets: `WS_MAX_CONNS_PER_USER` for one user (5) and
   `WS_MAX_CONNS` in all (1000). Past either: 4429 "too many connections".

Then the server sends `system:ready`.

### Messages

Every message is a JSON text message. The client sends:

```json
{ "event": "system:ping", "id": "abc" }
{ "event": "chat:sendMessage", "id": "abc", "data": { "chatId": 12, "content": "..." } }
{ "event": "chat:editMessage", "id": "abc", "data": { "chatId": 12, "messageId": 40, "content": "..." } }
```

`id` may be left out. It is the client's own, up to 64 characters: the
answer carries it back, so the client knows which message it answers.

The server sends `{"event", "id", "data"}`:

| Event | When | `data` |
| --- | --- | --- |
| `system:ready` | first, once the socket is signed in | `{"userId": 7, "serverTime": "2026-12-28T10:00:00Z"}` |
| `system:pong` | the answer to `system:ping` | `{}` |
| `chat:userMessage` | the student's message is saved | `{"chatId": 12, "message": {…}}`, after an edit also `"edited": true, "removedAfterId": 40` |
| `chat:chunk` | the next piece of the AI's answer | `{"chatId": 12, "messageId": 41, "chunk": "Cells are "}` |
| `chat:message` | the whole answer is saved | `{"chatId": 12, "message": {…}, "skippedFiles": 0}`, and `"chatTitle"` when the answer named the chat |
| `chat:error` | a message that could not be served, or an answer that failed | `{"chatId", "messageId", "code", "message", "retryAfter"}`: see [chat:error](#chaterror) |

A `message` is a message as `GET /api/v1/chat/:id` sends it: `{id, role,
content, status, errorCode, createdAt}`.

A `chat:error` never closes the socket.

### The chat

`chat:sendMessage {chatId, content}` asks the AI. These checks come first,
in this order, and a message that fails one is not saved:

1. `content`, trimmed: 1 to 4000 characters. Else `invalid_message`
   "Message must be 1–4000 characters".
2. The chat must be the student's own, in a workspace they are still in.
   Someone else's chat (the workspace's owner's too), a deleted one, and the
   student's own in a workspace they have left are all `not_found` "Chat not
   found".
3. One answer per chat at a time: `busy` "Please wait for the current
   answer to finish".
4. The "ai-chat" limit: 30 messages an hour per user, apart from the 10 AI
   generations. Past it: `rate_limited`, with `retryAfter` (up to 120
   seconds: one message comes back every 2 minutes). It counts only the
   messages that passed 1 to 3.

These `chat:error`s carry the chat's `chatId` and the message's `id`.

Then the server saves the message, and sends `chat:userMessage` to every
socket of the student, so a second tab sees it too. It reads the
workbench's files: the ones that are ready, at most 10 (the lowest ids
first). The others are left out, and counted in `skippedFiles`: still being
read, failed, past the ten, or without a Gemini copy. A chat never fails
for its files: without any, the AI says that it answers from general
knowledge. The AI also reads the chat's last 20 messages before the
question (only questions with their complete answers, at most 12,000
characters), and answers in the student's language. The chunks follow,
then `chat:message`. The first answer that ends well names a chat that is
still "New chat" after its question (60 characters, "…" when cut).

An answer that fails keeps the text that came, with its status "failed",
and its code as its `errorCode`. Its `chat:error` carries the answer's
`messageId`, but for an answer that could not even begin: its row was
never made.

`chat:editMessage {chatId, messageId, content}` changes one of the
student's questions and asks again. It has the same checks, and also: the
message must be a question of the student in this chat, else `not_found`
"Message not found". Then, in one transaction, the question changes and every message
after it is deleted; `chat:userMessage` says `"edited": true,
"removedAfterId": <messageId>`: **the frontend removes every message after
that one**, and a new answer comes, as for a new message.

The answer is written on the server's time, not the socket's: when the
student closes the tab, it goes on, and is saved, so a reload shows it. It
has used the AI's quota once begun, so stopping it would only lose it. When
the server stops, it takes no new message ("The server is restarting.
Please send your message again in a moment."), gives the answers being
written 5 seconds to end, and stops the rest: they are saved "stopped",
with the text that came, and their sockets get a `chat:error` with the code
"stopped". The sockets close after that.

### chat:error

Every error that the client gets is a `chat:error`, with a `code` for the
frontend and a `message` for the student:

```json
{ "event": "chat:error", "id": "abc", "data": { "chatId": 12, "messageId": 41, "code": "unavailable", "message": "The AI service is not available. Try again later." } }
```

`id` is the id of the client's message that it answers. `chatId` is there
when the error is about a chat, `messageId` when an answer was begun (its
row exists, "failed" or "stopped"), and `retryAfter`, in seconds, only with
`rate_limited`.

| `code` | When | `message` |
| --- | --- | --- |
| `invalid_message` | not JSON, no `event` or an unknown one, a binary message, `data` of the wrong shape, a text of the wrong length | "Invalid message", "Unknown event", "Message must be 1–4000 characters" |
| `not_found` | the chat, or the question to edit, is not the student's | "Chat not found", "Message not found" |
| `busy` | the chat's answer is being written | "Please wait for the current answer to finish" |
| `rate_limited` | the "ai-chat" limit, or Gemini's free tier (`retryAfter` 60); more than 10 messages in 10 seconds on one socket (`retryAfter` 1) | "The AI is busy right now (free limit reached). Try again in a minute.", "Too many messages, slow down" |
| `unavailable` | the AI is down, or refuses the server's key or model; Redis is down; the server is restarting | "The AI service is not available. Try again later.", "Service temporarily unavailable", "The server is restarting. Please send your message again in a moment." |
| `not_configured` | the server has no `GEMINI_API_KEY` | "AI is not configured on this server." |
| `invalid_output` | the AI blocked its answer, or wrote nothing usable | "The AI could not answer this. Try asking in another way." |
| `timeout` | the answer took too long (90 seconds of stream; 110 with the wait for a free AI place) | "The AI took too long. Try a shorter question." |
| `truncated` | the answer passed 2048 tokens or 20,000 characters: its text is kept, cut | "The answer was too long, so it was cut off." |
| `stopped` | the server stopped while the answer was being written | "The server is restarting, so the answer was stopped. Please send your message again." |
| `internal` | a bug, or the database failed | "Internal server error", "Something went wrong with this answer. Please try again." |

A failed answer keeps its code as its `errorCode`: `GET /api/v1/chat/:id`
shows it. A stopped one keeps none (its `status` says "stopped"). One more
`errorCode` comes only from the database: "interrupted", an answer that a
server left half written when it crashed, which the next start marks. The
codes and messages of the AI's errors come from the same table as the
answers of the generation routes (`internal/ai/aierr`).

### Limits

- A message may be 16 KB. A larger one closes the socket with 1009.
- A client may send 10 messages at once, then 1 a second (10 per 10
  seconds). A message over that gets `chat:error` `rate_limited` "Too many
  messages, slow down". The third time in the socket's life closes it with
  1008 "too many messages".
- A client that does not read what the server sends: when 64 messages wait
  for it, the socket closes with 1008 "slow consumer".
- A student may send 30 messages an hour to the AI ("ai-chat"), and each
  chat writes one answer at a time.
- The server pings every 30 seconds. A client that does not answer within
  10 seconds is dropped, without a close frame: the browser sees 1006.
  Browsers answer pings by themselves.
- The HTTP server's `ReadTimeout` (30 s) and `WriteTimeout` (60 s) do not cut
  a socket: net/http clears them when the socket takes the connection over.
  `server/socket_test` proves it, with timeouts of 1 second.

### Close codes

| Code | Reason | What the frontend does |
| --- | --- | --- |
| 1000 | | a normal close, by either side |
| 1001 | server restarting | the server is stopping: reconnect after a moment |
| 1006 | (no close frame) | the connection was lost, or a ping got no answer: reconnect |
| 1008 | slow consumer, too many messages | the client broke a limit |
| 1009 | read limited at 16385 bytes | a message over 16 KB (the reason is coder/websocket's own) |
| 1011 | try again later | Redis is down: reconnect after a pause |
| 4401 | unauthorized, token expired, logged out | refresh the access token if it expired, get a new ticket, reconnect; after "logged out", sign out |
| 4429 | too many connections | too many sockets are open: close one, or wait |

A browser:

```js
const { ticket } = await post("/chat/ws-ticket"); // POST /api/v1/chat/ws-ticket, with the access token
const ws = new WebSocket(`wss://api.example.com/chat?ticket=${ticket}`);
ws.onmessage = (e) => { const msg = JSON.parse(e.data); … };
ws.onclose = (e) => { if (e.code === 4401) { /* get a new ticket and reconnect */ } };
```

The server logs each socket's open and close, with the user id, the close
code and how long it was open. It never logs the ticket, the token or what
the messages say.
