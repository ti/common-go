-- A field that can have no value (dbtest.Item.DueTime).
ALTER TABLE dbtest_items ADD COLUMN due_time timestamptz(6);
