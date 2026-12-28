CREATE TABLE public.docs (
    id integer,
    body tsvector,
    title tsvector
);

CREATE INDEX idx_docs_title ON public.docs USING gist (title);
