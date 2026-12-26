# gitea

The goal of Gitea is to make the easiest, fastest, and most painless way of

Upstream: https://github.com/go-gitea/gitea
Validation: not validated yet

## Start it

In the folder that holds compose.yaml and .env:

    docker compose up -d
    docker compose ps

## Open it

Published on this machine only: http://localhost:8022

## Data

These live in named Docker volumes (`docker volume ls | grep gitea`); `docker compose down -v` deletes them: data.

## Optional settings

.env lists 4 settings the upstream documents, commented out, such as ENABLE_SOURCEMAP, GITEA_TEST_E2E_DEBUG, GITEA_TEST_E2E_FLAGS, GITEA_TEST_E2E_TIMEOUT_FACTOR. To use one, remove the "# " before it in .env and run `docker compose up -d` again.

## Secrets

.env holds the generated secrets in plain text. Keep it private (mode 0600) and out of version control;
composewright keeps an encrypted copy, so `composewright show gitea --reveal` prints them again.
