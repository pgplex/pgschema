CREATE TABLE IF NOT EXISTS users (
    id integer,
    email varchar(255) NOT NULL,
    name varchar(100),
    code text COLLATE "C",
    CONSTRAINT users_pkey PRIMARY KEY (id)
);

CREATE INDEX IF NOT EXISTS idx_users_code ON users (lower(code));

CREATE INDEX IF NOT EXISTS idx_users_code_default ON users (lower(code) COLLATE "default");

CREATE INDEX IF NOT EXISTS idx_users_email ON users (email varchar_pattern_ops);

CREATE INDEX IF NOT EXISTS idx_users_email_include ON users (email) INCLUDE (name);

CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_unique ON users (email) NULLS NOT DISTINCT;

CREATE INDEX IF NOT EXISTS idx_users_id ON users (id);

CREATE INDEX IF NOT EXISTS idx_users_name ON users (name);

CREATE INDEX IF NOT EXISTS idx_users_name_collate ON users (name COLLATE "C" DESC, lower(email::text) COLLATE "C");

CREATE INDEX IF NOT EXISTS "public.idx_users" ON users (email, name);
