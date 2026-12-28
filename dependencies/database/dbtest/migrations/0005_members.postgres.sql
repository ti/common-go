-- A table with a key of two fields (dbtest.MemberTable), in parts by hash: a
-- unique index has to hold the field that chooses the part, and there is no index
-- over all of them.
CREATE TABLE IF NOT EXISTS dbtest_members (
    group_id  text COLLATE "C" NOT NULL,
    user_id   bigint NOT NULL,
    role      text NOT NULL DEFAULT 'reader',
    visits    bigint NOT NULL DEFAULT 0,
    tags      text[],
    seen_time timestamptz(6),
    seat      text,
    PRIMARY KEY (group_id, user_id),
    UNIQUE (group_id, seat)
) PARTITION BY HASH (group_id);
CREATE TABLE IF NOT EXISTS dbtest_members_0 PARTITION OF dbtest_members FOR VALUES WITH (MODULUS 3, REMAINDER 0);
CREATE TABLE IF NOT EXISTS dbtest_members_1 PARTITION OF dbtest_members FOR VALUES WITH (MODULUS 3, REMAINDER 1);
CREATE TABLE IF NOT EXISTS dbtest_members_2 PARTITION OF dbtest_members FOR VALUES WITH (MODULUS 3, REMAINDER 2);
