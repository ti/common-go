-- A table whose unique indexes are on fields that can be missing (dbtest.LabelTable).
CREATE TABLE IF NOT EXISTS dbtest_labels (
    id    varchar(64) COLLATE utf8mb4_bin NOT NULL PRIMARY KEY,
    kind  varchar(64) COLLATE utf8mb4_bin NOT NULL,
    `key` varchar(64) COLLATE utf8mb4_bin,
    alias varchar(64) COLLATE utf8mb4_bin
);
