CREATE DOMAIN int_list AS integer[];
CREATE DOMAIN text_list AS text[];

-- Unchanged on both sides: none of it may appear in the plan.
CREATE TYPE kept AS (id integer, items int_list);

CREATE TYPE item_added AS (id integer);
CREATE TYPE item_changed AS (id integer, items int_list);
