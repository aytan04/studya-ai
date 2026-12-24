-- +goose Up
-- For the background processor (day 11). It uploads each new resource to
-- Gemini and, for PDF and text files, saves their text as HTML in
-- content_html. These two columns record how that went.
--
-- Both allow NULL: rows that already exist have no values for them, and most
-- rows never need them.
ALTER TABLE resources
    -- Why extraction_status is 'failed', in words the user may see, such as
    -- "This PDF has no readable text". The processor writes only its own fixed
    -- sentences here, never an error from Go or from Gemini.
    ADD COLUMN extraction_error      TEXT,
    -- When a worker took the file, while extraction_status is 'processing'.
    -- A file that stays 'processing' long after this time was left behind by
    -- a server that stopped in the middle, and is taken again.
    ADD COLUMN processing_started_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE resources
    DROP COLUMN processing_started_at,
    DROP COLUMN extraction_error;
