-- Which people the operator has offered a restricted model to. A model that
-- is not restricted is everybody's and has no rows here; the operator is
-- offered every model and has none either. The model is named as it is at
-- the endpoint, which is how the configuration lists it.
CREATE TABLE model_offers (
    person TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    model  TEXT NOT NULL,
    PRIMARY KEY (person, model)
);
