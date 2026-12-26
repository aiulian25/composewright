# bookstack

The LinuxServer.io team brings you another container release featuring:

Upstream: https://github.com/linuxserver/docker-bookstack
Validation: not validated yet

## Start it

In the folder that holds compose.yaml and .env:

    docker compose up -d
    docker compose ps

## Open it

Published on this machine only: http://localhost:6875

## Data

These live in named Docker volumes (`docker volume ls | grep bookstack`); `docker compose down -v` deletes them: config, mariadb-data.

## After the first start

- The default username is admin@admin.com with the password of password, access the container at http://<host ip>:6875. (README.md:62)
- APP_KEY was generated for you; it is in .env
- DB_PASSWORD was generated for you; it is in .env
- MARIADB_ROOT_PASSWORD was generated for you; it is in .env
- bookstack: upstream bind mount /path/to/bookstack/config:/config is a named volume here (use --storage bind for a host folder)
- bookstack: DB_HOST was left for a database you run; the stack runs docker.io/library/mariadb:11.8 as mariadb and points DB_HOST at it

## Secrets

.env holds the generated secrets in plain text. Keep it private (mode 0600) and out of version control;
composewright keeps an encrypted copy, so `composewright show bookstack --reveal` prints them again.
