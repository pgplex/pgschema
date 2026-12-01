CREATE OR REPLACE FUNCTION create_hello(
    p_title text
)
RETURNS void
LANGUAGE plpgsql
VOLATILE
SET search_path = ''
AS $$
BEGIN
  INSERT INTO public.test (title) VALUES (p_title);
END;
$$;

CREATE OR REPLACE FUNCTION demo_fn()
RETURNS integer
LANGUAGE plpgsql
VOLATILE
SECURITY DEFINER
SET search_path = '', public, extensions
AS $$
BEGIN
    RETURN 1;
END;
$$;
