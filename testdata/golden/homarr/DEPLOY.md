# homarr

Upstream: https://github.com/homarr-labs/homarr
Validation: not validated yet

## Start it

In the folder that holds compose.yaml and .env:

    docker compose up -d
    docker compose ps

## Open it

Published on this machine only: http://localhost:7575

## Data

These live in named Docker volumes (`docker volume ls | grep homarr`); `docker compose down -v` deletes them: appdata.

## Optional settings

.env lists 16 settings the upstream documents, commented out, such as BASE_URL, DEMO_MODE, DEMO_READ_ONLY, DOCKER_SOCKET_PATHS, ENABLE_KUBERNETES. To use one, remove the "# " before it in .env and run `docker compose up -d` again.

## After the first start

- AUTH_SECRET was generated for you; it is in .env
- SECRET_ENCRYPTION_KEY was generated for you; it is in .env

## Secrets

.env holds the generated secrets in plain text. Keep it private (mode 0600) and out of version control;
composewright keeps an encrypted copy, so `composewright show homarr --reveal` prints them again.
