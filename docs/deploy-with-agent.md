# Deploy with an agent

An agent (Claude Code, Codex or a similar CLI) can do the full deployment for you. It connects to the VPS with SSH, installs Docker and Tailscale, copies the code, starts the server and checks that the API is private.

This method does not use Coolify. It runs Docker Compose directly on the VPS. If Coolify is on the VPS, it continues to operate, but it does not manage shttodo.

## Before you start

You must do these steps yourself. An agent cannot do them:

1. Make the tokens. Refer to [Get the tokens](../README.md#get-the-tokens). Copy `.env.example` to `.env` in this repository and set the values. The agent copies this file to the VPS, so the tokens do not go in the prompt.
2. Make sure that you can connect to the VPS with SSH as `root` or as a user with `sudo`, without a password prompt (SSH key).
3. In the [Tailscale admin console](https://login.tailscale.com/admin/dns), enable **MagicDNS** and **HTTPS certificates**.
4. Make sure that the computer with the agent is on your tailnet.

## The prompt

1. Open the agent in the root of this repository on your computer.
2. Copy the prompt below. Replace the VPS address with your SSH target: `user@ip` or a host alias from `~/.ssh/config`, for example `master`.
3. Paste it in the agent.

When the agent runs `tailscale up` for the first time, it shows a login URL. Open the URL and approve the VPS.

````text
Deploy shttodo from this repository to my VPS. Do all the steps yourself with SSH. Stop and tell me if a step fails.

VPS_SSH=root@203.0.113.10

First read README.md, .env.example, docker-compose.yml and docs/deploy-coolify-tailscale.md (only for the network design: the port is on 127.0.0.1 and Tailscale Serve is the only way in).

Steps:
1. Run `ssh $VPS_SSH true` to check the connection. Use sudo for root commands if the user is not root.
2. If Docker with the compose plugin is not installed, install it with `curl -fsSL https://get.docker.com | sh`.
3. If Tailscale is not installed, install it with `curl -fsSL https://tailscale.com/install.sh | sh`. If the VPS is not logged in to Tailscale, run `tailscale up --accept-dns=false` and show me the login URL. Wait until `tailscale status` shows that it is connected.
4. Copy this repository to /opt/shttodo on the VPS with rsync. Exclude .git, .env and *.db.
5. Copy my local .env to /opt/shttodo/.env with scp. Set the file mode to 600. Never print the file or the tokens. If .env is missing or a required value is empty, stop and tell me.
6. Find a free port on the VPS: keep SHTTODO_HOST_PORT from .env if `ss -ltn` shows that it is free, else set the next free port in the VPS .env.
7. Run `docker compose up -d --build` in /opt/shttodo. The logs must show `shttodo listening on :8080`.
8. Run `tailscale serve --bg --https=443 http://127.0.0.1:<port>`. If port 443 is already in use by Serve, use 8443. Get the URL from `tailscale serve status`.
9. Do the checks:
   a. `ss -ltn` on the VPS shows 127.0.0.1:<port>, not 0.0.0.0:<port>.
   b. From my computer, `curl -m 5 http://<vps-public-ip>:<port>/api/groups` fails or times out.
   c. From my computer, `set -a; . ./.env; set +a; curl -H "Authorization: Bearer $SHTTODO_API_TOKEN" <tailscale-url>/api/groups` returns JSON.
10. Tell me the server URL and the two export lines for my shell profile (SHTTODO_SERVER_URL and SHTTODO_API_TOKEN). Show the token as <api-token>, not the real value.

Do not change docker-compose.yml. Do not open firewall ports. Do not enable Tailscale SSH, exit node or subnet routes.
````

## Update the server

Paste this in the agent, in the root of the repository:

```text
Update shttodo on my VPS (SSH target `root@203.0.113.10`): rsync this repository to /opt/shttodo (exclude .git, .env and *.db), then run `docker compose up -d --build` there and check that the logs show `shttodo listening on :8080`.
```

The database is on the `shttodo-data` Docker volume. An update does not change it. For backups, refer to [Back up the database](deploy-coolify-tailscale.md#7-back-up-the-database).
