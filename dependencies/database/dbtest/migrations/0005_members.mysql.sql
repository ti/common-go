-- A table with a key of two fields (dbtest.MemberTable).
CREATE TABLE IF NOT EXISTS dbtest_members (
    group_id  varchar(64) COLLATE utf8mb4_bin NOT NULL,
    user_id   bigint NOT NULL,
    role      varchar(64) NOT NULL DEFAULT 'reader',
    visits    bigint NOT NULL DEFAULT 0,
    tags      json,
    seen_time datetime(6),
    seat      varchar(64) COLLATE utf8mb4_bin,
    PRIMARY KEY (group_id, user_id),
    UNIQUE KEY dbtest_members_seat (group_id, seat)
);
