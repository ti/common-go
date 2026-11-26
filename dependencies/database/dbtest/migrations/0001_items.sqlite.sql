-- Table of the conformance suite (dbtest.Table). SQLite compares text
-- bytewise (BINARY) by default; times are text in UTC.
CREATE TABLE IF NOT EXISTS dbtest_items (
    id          text NOT NULL PRIMARY KEY,
    owner       text NOT NULL,
    title       text NOT NULL DEFAULT '',
    body        text,
    labels      text,
    `rank`      integer NOT NULL DEFAULT 0,
    etag        text,
    create_time text NOT NULL
);
CREATE INDEX IF NOT EXISTS dbtest_items_owner_idx ON dbtest_items (owner, create_time DESC, id DESC);
