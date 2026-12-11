CREATE DOMAIN int_list AS integer[];
CREATE DOMAIN text_list AS text[];

-- Unchanged on both sides: none of it may appear in the plan.
CREATE TYPE kept AS (id integer, items int_list);

-- Existing composites: one gains an attribute typed on a domain over an
-- array, one switches from one such domain to another.
CREATE TYPE item_added AS (id integer, items int_list);
CREATE TYPE item_changed AS (id integer, items text_list);

-- Added: everything that can name a domain over an array as its type. Each
-- dependent sorts before the new domain by name, so the order must come from
-- the type graph.
CREATE DOMAIN uuid_list AS uuid[];
CREATE DOMAIN nested_list AS uuid_list;
CREATE TYPE create_order AS (id integer, items uuid_list, nested nested_list, batches uuid_list[]);
CREATE TYPE list_range AS RANGE (subtype = uuid_list);

CREATE FUNCTION add_item(state int_list, item integer) RETURNS int_list
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT array_append(state, item)::int_list $$;

CREATE FUNCTION remove_item(state int_list, item integer) RETURNS int_list
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT array_remove(state, item)::int_list $$;

CREATE AGGREGATE collect_items(integer) (
    SFUNC = add_item,
    STYPE = int_list,
    INITCOND = '{}',
    MSFUNC = add_item,
    MINVFUNC = remove_item,
    MSTYPE = int_list,
    MINITCOND = '{}'
);
