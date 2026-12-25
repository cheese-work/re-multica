-- unaccent lets search match text across diacritics. It is a trusted extension
-- and only used at query time, so no table or index is rewritten.
CREATE EXTENSION IF NOT EXISTS unaccent;
