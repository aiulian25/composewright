# zigbee2mqtt

Allows you to use your Zigbee devices <b>without</b> the vendor's bridge or gateway.

Upstream: https://github.com/Koenkk/zigbee2mqtt
Validation: not validated yet

## Start it

In the folder that holds compose.yaml and .env:

    docker compose up -d
    docker compose ps

## Open it

Published on this machine only: http://localhost:8080

## Secrets

.env holds the generated secrets in plain text. Keep it private (mode 0600) and out of version control;
composewright keeps an encrypted copy, so `composewright show zigbee2mqtt --reveal` prints them again.
