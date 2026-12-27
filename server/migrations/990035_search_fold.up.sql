-- old-version-safe: Adds an unused normalization function; existing search SQL and stored text are unchanged.
-- The dictionary is fixed while the expression index exists. Rebuild the index if its rules change.
CREATE FUNCTION public.search_fold(text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$ SELECT public.unaccent('public.unaccent'::regdictionary, $1) $$;
