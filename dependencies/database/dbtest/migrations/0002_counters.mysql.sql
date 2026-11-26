-- Counter table of the conformance suite (dbtest.CounterTable). The key of a
-- counter is (project, key); views of GetDatabase set the project.
CREATE TABLE IF NOT EXISTS dbtest_counters (
    project varchar(64)  COLLATE utf8mb4_bin NOT NULL DEFAULT '',
    `key`   varchar(255) COLLATE utf8mb4_bin NOT NULL,
    count   bigint NOT NULL,
    PRIMARY KEY (project, `key`)
);
