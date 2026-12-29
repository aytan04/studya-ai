-- name: CreateContactMessage :one
-- CreateContactMessage saves a message of the contact form. Its status starts
-- as 'pending': the email to the team's inbox is sent after the answer.
INSERT INTO contact_messages (name, email, subject, message, ip)
VALUES (sqlc.arg(name), sqlc.arg(email), sqlc.arg(subject), sqlc.arg(message), sqlc.narg(ip))
RETURNING id;

-- name: SetContactMessageStatus :exec
-- SetContactMessageStatus records whether the message's email went out:
-- 'sent' or 'failed'.
UPDATE contact_messages SET status = sqlc.arg(status) WHERE id = sqlc.arg(id);
