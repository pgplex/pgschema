CREATE TABLE public.docs (
    id integer,
    body tsvector,
    title tsvector
);

CREATE INDEX idx_docs_title ON public.docs USING gist (title tsvector_ops (siglen=200));

CREATE INDEX idx_docs_body ON public.docs USING gist (body tsvector_ops (siglen=100), title);
