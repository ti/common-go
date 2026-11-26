-- Counter table of the conformance suite (dbtest.CounterTable). The key of a
-- counter is (project, key); views of GetDatabase set the project.
CREATE TABLE IF NOT EXISTS dbtest_counters (
    project text    NOT NULL DEFAULT '',
    `key`   text    NOT NULL,
    count   integer NOT NULL,
    PRIMARY KEY (project, `key`)
);
