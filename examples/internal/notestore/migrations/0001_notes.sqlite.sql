-- Notes of note.v1.NoteService (SQLite 3.38+: JSON functions built in).
-- Text compares bytewise by default. Labels are a JSON array; times are text
-- in UTC with microseconds, written by the SQL adapter.
CREATE TABLE IF NOT EXISTS notes (
    id          text NOT NULL PRIMARY KEY,
    owner       text NOT NULL,
    title       text NOT NULL,
    body        text,
    labels      text,
    etag        text NOT NULL,
    create_time text NOT NULL,
    update_time text NOT NULL
);

-- Serves ListNotes: one owner's notes, newest first, id as the tiebreaker.
CREATE INDEX IF NOT EXISTS notes_owner_list_idx ON notes (owner, create_time DESC, id DESC);
