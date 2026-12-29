-- A table whose unique indexes are on fields that can be missing (dbtest.LabelTable).
CREATE TABLE IF NOT EXISTS dbtest_labels (
    id    text PRIMARY KEY,
    kind  text NOT NULL,
    key   text,
    alias text
);
