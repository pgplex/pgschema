-- "char" is a one-byte type. Without the quotes, char means character(1).
CREATE TABLE public.items (
    id integer NOT NULL,
    kind "char" DEFAULT 'a' NOT NULL,
    flags "char"[],
    code char,
    thousands numeric(5,-3),
    ratio numeric(3,5)
);
