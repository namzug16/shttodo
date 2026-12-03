# Deploy with an agent

An agent (Claude Code, Codex or a similar CLI) can do the full deployment for you. It connects to the VPS with SSH, installs Docker and Tailscale, copies the code, starts the server, logs in to Codex and checks that the API is private.

## How it works

```
CLI (tailnet device) --HTTPS--> tailscale serve (VPS) --> 127.0.0.1:<port> --> shttodo container
shttodo container --long polling--> Telegram API (outbound only)
shttodo container --codex exec--> OpenAI (outbound only)
```

- The container publishes its port on `127.0.0.1` only. Tailscale Serve is the only way in. Only devices on your tailnet can reach the API.
- The server always uses an agent CLI. The default is Codex. The agent writes each reminder and answers each message that you send to the bot. Refer to [The agent](#the-agent).

## Before you start

You must do these steps yourself. An agent cannot do them:

1. Make the tokens. Refer to [Get the tokens](../README.md#get-the-tokens). Copy `.env.example` to `.env` in this repository and set the values. The agent copies this file to the VPS, so the tokens do not go in the prompt.
2. Make sure that you can connect to the VPS with SSH as `root` or as a user with `sudo`, without a password prompt (SSH key).
3. In the [Tailscale admin console](https://login.tailscale.com/admin/dns), enable **MagicDNS** and **HTTPS certificates**. If Serve is not enabled on your tailnet, `tailscale serve` shows a URL to enable it.
4. Make sure that the computer with the agent is on your tailnet.
5. Have a ChatGPT account or an OpenAI API key for Codex. Refer to [Log in to Codex](#log-in-to-codex).

## The prompt

1. Open the agent in the root of this repository on your computer.
2. Copy the prompt below. Replace the VPS address with your SSH target: `user@ip` or a host alias from `~/.ssh/config`, for example `master`.
3. Paste it in the agent.

The agent shows you two URLs: the Tailscale login for the VPS and the Codex device login. Open each URL and approve.

````text
Deploy shttodo from this repository to my VPS. Do all the steps yourself with SSH. Stop and tell me if a step fails.

VPS_SSH=root@203.0.113.10

First read README.md, .env.example, docker-compose.yml and docs/deploy-with-agent.md (the network design: the port is on 127.0.0.1 and Tailscale Serve is the only way in).

Steps:
1. Run `ssh $VPS_SSH true` to check the connection. Use sudo for root commands if the user is not root.
2. If Docker with the compose plugin is not installed, install it with `curl -fsSL https://get.docker.com | sh`.
3. If Tailscale is not installed, install it with `curl -fsSL https://tailscale.com/install.sh | sh`. If the VPS is not logged in to Tailscale, run `tailscale up --accept-dns=false` and show me the login URL. Wait until `tailscale status` shows that it is connected.
4. Copy this repository to /opt/shttodo on the VPS with rsync. Exclude .git, .env and *.db.
5. Copy my local .env to /opt/shttodo/.env with scp. Set the file mode to 600. Never print the file or the tokens. If .env is missing or a required value is empty, stop and tell me.
6. Find a free port on the VPS: keep SHTTODO_HOST_PORT from .env if `ss -ltn` shows that it is free, else set the next free port in the VPS .env.
7. Run `docker compose up -d --build` in /opt/shttodo. The logs must show `shttodo listening on :8080`.
8. If `docker compose exec -T shttodo codex login status` shows that Codex is not logged in, run `docker compose exec -T shttodo codex login --device-auth` in the background and show me the URL and the code. Wait until `codex login status` shows that it is logged in. Never print ~/.codex/auth.json.
9. Test the agent: `docker compose exec -T shttodo sh -c "printf 'Write a short reminder.\n\nPending items:\nwork\n  #12 Review PRs\n' | \$REMINDER_AGENT_COMMAND"` must print a reminder.
10. Run `tailscale serve --bg --https=443 http://127.0.0.1:<port>`. If port 443 is already in use by Serve, use 8443. If Serve is not enabled on the tailnet, show me the URL to enable it and wait. Get the URL from `tailscale serve status`.
11. Do the checks:
   a. `ss -ltn` on the VPS shows 127.0.0.1:<port>, not 0.0.0.0:<port>.
   b. From my computer, `curl -m 5 http://<vps-public-ip>:<port>/api/groups` fails or times out.
   c. From my computer, `set -a; . ./.env; set +a; curl -m 90 -H "Authorization: Bearer $SHTTODO_API_TOKEN" <tailscale-url>/api/groups` returns JSON. The first request can be slow, because Tailscale gets the TLS certificate.
12. Tell me the server URL and the two export lines for my shell profile (SHTTODO_SERVER_URL and SHTTODO_API_TOKEN). Show the token as <api-token>, not the real value.

Do not change docker-compose.yml. Do not open firewall ports. Do not enable Tailscale SSH, exit node or subnet routes.
````

The compose file maps the port as `127.0.0.1:<port>:8080`. Do not change it to `<port>:8080`. Docker publishes ports past `ufw`, so a port without `127.0.0.1` is public even if the firewall blocks it.

`--accept-dns=false` keeps the DNS settings of the VPS. Other apps on the VPS continue to resolve names as before.

## Update the server

Paste this in the agent, in the root of the repository:

```text
Update shttodo on my VPS (SSH target `root@203.0.113.10`): rsync this repository to /opt/shttodo (exclude .git, .env and *.db), then run `docker compose up -d --build` there and check that the logs show `shttodo listening on :8080`.
```

The database is on the `shttodo-data` Docker volume and the Codex login is on the `codex-home` volume. An update does not change them.

## Configure the CLI

On each machine that uses shttodo (it must be on the tailnet):

```bash
git clone <repo-url> && cd shttodo && go install .
export SHTTODO_SERVER_URL=https://<vps>.<tailnet>.ts.net
export SHTTODO_API_TOKEN=<api-token>
shttodo group list
```

Put the two `export` lines in your shell profile. AI agents read the same variables.

## The agent

### Reminders

1. At each reminder time, the server makes the plain list of pending items.
2. The server runs `REMINDER_AGENT_COMMAND` with `sh -c`.
3. The server writes this text to the stdin of the command:

   ```
   <REMINDER_AGENT_PROMPT>

   Now: Saturday 2026-11-28 15:00

   Pending items:
   🔁 Habits for today
     • Gym

   📋 To-dos in work
     • ⚠️ Review PRs (high, overdue since 2026-11-27)
   ```

4. The server sends the stdout of the command as the message text.

Rules:

- `/list` in Telegram shows the plain list immediately, without the agent.
- If the command fails, writes nothing or runs for more than 3 minutes, the server sends the plain list. The error is in the server log.
- The server cuts the text at 4000 characters. Telegram does not accept more than 4096.
- If `REMINDER_AGENT_PROMPT` is empty, the server uses a built-in prompt: an aggressive "JUST DO IT!" coach, one item per line with an emoji, overdue and high priority items first, plain text.

### Messages

Each message to the bot that does not start with `/` goes to the agent. The agent gets the pending items, the groups and the time. It decides what to do:

- A question gets an answer from your tasks:

  ```
  do i gotta do something for today?
  ```

  ```
  Yes: Review PRs is overdue since yesterday. Do it first. The gym is still open for today.
  ```

- A new task gets added. The agent writes it in the marker syntax (`ADD Deliver the report #work @2026-12-01`). The server checks it like `/add`, adds it and replies:

  ```
  Added to-do: Deliver the report (work, high, due 2026-12-01)
  ```

- A new habit gets added. The agent writes `HABIT Gym`.

- An item that you did gets marked done. Write "I went to the gym". The agent sees the item IDs (you do not) and writes `DONE habit 1`. The server replies:

  ```
  Done ✅ Gym (streak 4)
  ```

Rules:

- The agent can answer, add to-dos and habits, mark items done or not done, change to-dos, make a to-do a habit, and delete items.
- Before the bot changes a to-do, makes it a habit or deletes an item, it sends a preview with **Confirm** and **Cancel** buttons. Nothing changes until you push **Confirm**. A new message cancels the preview.
- The agent can use only the groups that exist. If no group is applicable, the task goes to `master`. To add a group, send `/new_group name`.
- Make sure that the reply is correct. If a new task is not correct, tell the bot to change or delete it.
- `/add` does not use the agent. Use it for exact titles, or when the agent does not operate.
- The bot does not read other messages while the agent operates (usually some seconds).
- The prompt for messages is built in. `REMINDER_AGENT_PROMPT` is only for the reminders.

### The Codex command

The default command in `docker-compose.yml` is:

```bash
codex exec -m gpt-6-luna -c model_reasoning_effort=low --sandbox read-only --skip-git-repo-check --ephemeral -
```

| Part | Why |
|---|---|
| `exec` | runs one time without a UI. The progress goes to stderr. Only the last answer goes to stdout |
| `-m gpt-6-luna` | the most efficient model in Codex, for short, high-volume tasks |
| `-c model_reasoning_effort=low` | less reasoning: faster and fewer tokens |
| `--sandbox read-only` | the agent cannot change files |
| `--skip-git-repo-check` | the server does not run in a Git repository. Without this flag, Codex stops |
| `--ephemeral` | Codex does not keep a session file for each run |
| `-` | read the prompt from stdin |

To use a different command, set `REMINDER_AGENT_COMMAND` in `.env`. Use single quotes. If the command contains `$`, type `$$`, because Docker Compose replaces `$`.

Model IDs change. To see the models that you can use, run `docker compose exec shttodo codex` and type `/model`. If Codex refuses a flag, run `codex exec --help` and change the command.

To use a fixed Codex version, set the build argument in `docker-compose.yml`. Run `npm view @openai/codex version` to get the latest version number:

```yaml
    build:
      context: .
      args:
        CODEX_VERSION: "<version>"
```

### Your own reminder prompt

```bash
REMINDER_AGENT_PROMPT='You are my strict coach. Write 3 lines maximum. Tell me the one task to do now and why. Plain text, no Markdown.'
```

```bash
REMINDER_AGENT_PROMPT='Escribe un recordatorio corto en español. Primero las tareas vencidas. Solo texto, sin Markdown.'
```

### Log in to Codex

Do one of these on the VPS, in `/opt/shttodo`. The login stays in the `codex-home` volume.

**ChatGPT account** (uses your plan limits). The server has no browser, so use the device code:

```bash
docker compose exec shttodo codex login --device-auth
```

Open the URL on your phone or computer and type the code.

**API key** (pay per token). Make a key at <https://platform.openai.com/api-keys>. Then save it in the Codex login:

```bash
docker compose exec -T shttodo codex login --with-api-key < key.txt
```

Both methods save the login in `/root/.codex/auth.json` in the container. Keep this file safe: it is the same as a password.

### Other agents

The contract is: prompt on stdin, message on stdout. Examples:

```bash
# Claude Code
REMINDER_AGENT_COMMAND='claude -p --model haiku'

# Any script
REMINDER_AGENT_COMMAND='/data/my-agent.sh'
```

Each agent CLI must be in the image. Change the `npm install` line in the `Dockerfile`.

## Back up the database

The database is one SQLite file on the `shttodo_shttodo-data` Docker volume. Use one of these:

- VPS snapshots from your hosting provider.
- A daily cron job on the host (needs the `sqlite3` package on the host). `.backup` is safe while the server runs:

  ```bash
  sqlite3 /var/lib/docker/volumes/shttodo_shttodo-data/_data/shttodo.db ".backup /root/backups/shttodo-$(date +%F).db"
  ```
