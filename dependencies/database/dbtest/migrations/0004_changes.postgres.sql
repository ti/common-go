-- A list of numbers, and a number that can have no value (dbtest.Item).
ALTER TABLE dbtest_items ADD COLUMN numbers bigint[], ADD COLUMN score double precision;
