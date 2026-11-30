# The server runs an agent CLI for every reminder and free-text message, so the image needs sh and Codex.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go SKILL.md ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /shttodo .

FROM node:22-slim
ARG CODEX_VERSION=latest
# node:22-slim has no CA certificates; the Telegram and OpenAI calls need them.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
RUN npm install -g @openai/codex@${CODEX_VERSION} && npm cache clean --force
COPY --from=build /shttodo /usr/local/bin/shttodo
ENV SHTTODO_DATABASE_PATH=/data/shttodo.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["shttodo"]
CMD ["serve"]
