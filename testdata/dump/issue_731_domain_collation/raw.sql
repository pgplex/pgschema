CREATE DOMAIN short_code AS varchar(8) COLLATE "C" DEFAULT 'xx' NOT NULL CHECK (length(VALUE) > 1);

CREATE TABLE t (code short_code PRIMARY KEY);
