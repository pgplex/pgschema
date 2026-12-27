DROP INDEX IF EXISTS idx_docs_title;

CREATE INDEX IF NOT EXISTS idx_docs_title ON docs USING gist (title tsvector_ops (siglen='200'));

CREATE INDEX IF NOT EXISTS idx_docs_body ON docs USING gist (body tsvector_ops (siglen='100'), title);
