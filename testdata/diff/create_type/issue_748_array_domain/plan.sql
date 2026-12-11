CREATE DOMAIN uuid_list AS uuid[];

CREATE TYPE list_range AS RANGE (
    subtype = uuid_list
);

CREATE DOMAIN nested_list AS uuid_list;

CREATE TYPE create_order AS (id integer, items uuid_list, nested nested_list, batches uuid_list[]);

ALTER TYPE item_added ADD ATTRIBUTE items int_list;

ALTER TYPE item_changed ALTER ATTRIBUTE items TYPE text_list;

CREATE OR REPLACE FUNCTION add_item(
    state int_list,
    item integer
)
RETURNS int_list
LANGUAGE sql
IMMUTABLE
AS $$ SELECT array_append(state, item)::int_list
$$;

CREATE OR REPLACE FUNCTION remove_item(
    state int_list,
    item integer
)
RETURNS int_list
LANGUAGE sql
IMMUTABLE
AS $$ SELECT array_remove(state, item)::int_list
$$;

CREATE AGGREGATE collect_items(integer) (
    SFUNC = add_item,
    STYPE = int_list,
    INITCOND = '{}',
    MSFUNC = add_item,
    MINVFUNC = remove_item,
    MSTYPE = int_list,
    MINITCOND = '{}'
);
