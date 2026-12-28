-- A table with a key of two fields (dbtest.MemberTable).
CREATE TABLE IF NOT EXISTS dbtest_members (
    group_id  text NOT NULL,
    user_id   integer NOT NULL,
    role      text NOT NULL DEFAULT 'reader',
    visits    integer NOT NULL DEFAULT 0,
    tags      text,
    seen_time text,
    seat      text,
    PRIMARY KEY (group_id, user_id),
    UNIQUE (group_id, seat)
);
