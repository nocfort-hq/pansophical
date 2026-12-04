# Running Pansophical as a sidecar

Use `pansophical proxy` when your agent runs as a service and nobody starts it with a command you can wrap: a Kubernetes pod, an ECS task, a docker compose service or a systemd unit. It runs the same model proxy as `pansophical record`, and writes the same recordings. Design: [decision note 0006](decisions/0006-sidecar-proxy-env-and-identity.md).

```sh
pansophical proxy --upstream https://api.openai.com/v1 --rotate 1h --keep 14d
# prints http://127.0.0.1:7080; set OPENAI_BASE_URL=http://127.0.0.1:7080 in the agent
```

- Name the agent with `--agent support-bot`; it is written on every recorded call. Without it, the host name is used (in Kubernetes, the pod name). Names need not be unique: every run gets its own recording.
- One upstream per proxy. An agent that calls OpenAI and Anthropic runs two proxies on two ports.
- The provider is guessed from the URL (`api.anthropic.com` is Anthropic, port 11434 is Ollama, anything else is OpenAI-compatible); `--provider` overrides it.
- Set `--rotate` for long-running services, so each recording part stays a manageable size, and `--keep` to delete old recordings.
- Write recordings to a mounted volume (`--out` or `PANSOPHICAL_OUT`), or they vanish with the container.
- Recordings are encrypted. Give the sidecar only the recording public key (`--encrypt-to` or `PANSOPHICAL_ENCRYPT_TO`), so decryption happens only where you keep the private key. See [keys.md](keys.md).
- `GET /healthz` answers 200 while the proxy runs. Its `recording` field says `degraded` if records are being lost, for example on a full disk; by default the proxy keeps forwarding either way.
- `--require-record` (off by default) is for teams whose rules say "no recording, no agent". While recording is known to be broken, new calls get HTTP 503 with `Retry-After: 1` and a JSON error naming Pansophical, instead of going out unrecorded, and each refusal is recorded as `pansophical.refused` when the recording can take it. It cannot take back a call that was already forwarded if its copy is lost afterwards: that is still a gap. `record` and `mcp` take the same flag (MCP clients get a JSON-RPC error).
- SIGTERM stops it: requests in flight get up to 25 seconds, then the recording is sealed.
- Add `--otlp 127.0.0.1:4318` to also receive OpenTelemetry traces.
- `pansophical env http://127.0.0.1:7080` prints the variables for the agent; `--format dotenv` writes a compose `env_file`, `--format powershell` a PowerShell script.

**Rollback:** point the agent's base URL back at the provider and remove the sidecar. Nothing else changes.

## Kubernetes

Containers in a pod share `127.0.0.1`, so the default address works.

```yaml
spec:
  containers:
    - name: agent
      image: example/agent:1.0
      env:
        - name: OPENAI_BASE_URL
          value: http://127.0.0.1:7080
    - name: pansophical
      image: example/pansophical:0.1   # an image with the pansophical binary
      args: ["proxy", "--upstream", "https://api.openai.com/v1", "--out", "/recordings", "--rotate", "1h",
             "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"]
      volumeMounts:
        - { name: recordings, mountPath: /recordings }
        - { name: keys, mountPath: /keys, readOnly: true }
      livenessProbe:
        httpGet: { path: /healthz, port: 7080 }
        periodSeconds: 10
  restartPolicy: Always
  volumes:
    - name: recordings
      persistentVolumeClaim: { claimName: agent-recordings }
    - name: keys
      secret: { secretName: pansophical-keys }   # signing.key and recording.pub only
```

The secret holds a signing private key made with `nocfort-adr keygen` and the public half of a recording key made with `pansophical keygen --recording`. The recording **private** key stays off the cluster, so the sidecar writes encrypted recordings it cannot read; decrypt them on your own machine with `--decrypt-key` ([keys.md](keys.md)). Without `--key` and `--encrypt-to`, Pansophical creates both keys inside the container on first start, and they are lost when the container is replaced, along with any way to read the recordings. Replicas can share both keys; each process still writes its own chain.

## Amazon ECS

With the `awsvpc` network mode, containers in a task share `127.0.0.1`.

```json
{
  "name": "pansophical",
  "image": "example/pansophical:0.1",
  "command": ["proxy", "--upstream", "https://api.openai.com/v1", "--out", "/recordings", "--rotate", "1h",
              "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"],
  "essential": false,
  "healthCheck": { "command": ["CMD", "pansophical", "env", "http://127.0.0.1:7080"], "interval": 10 },
  "mountPoints": [
    { "sourceVolume": "recordings", "containerPath": "/recordings" },
    { "sourceVolume": "keys", "containerPath": "/keys", "readOnly": true }
  ]
}
```

`essential: false` means the task keeps running if the sidecar stops. Set the agent container's `OPENAI_BASE_URL` to `http://127.0.0.1:7080` and give it a `dependsOn` on the sidecar with condition `HEALTHY`.

## Docker compose

Compose containers do not share `127.0.0.1`, so the proxy listens on all addresses inside the compose network and prints a warning. Do not publish its port to the host.

```yaml
services:
  agent:
    image: example/agent:1.0
    environment:
      OPENAI_BASE_URL: http://pansophical:7080
    depends_on: [pansophical]
  pansophical:
    image: example/pansophical:0.1
    command: ["proxy", "--upstream", "https://api.openai.com/v1", "--listen", "0.0.0.0:7080", "--out", "/recordings", "--rotate", "1h",
              "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"]
    volumes: ["./recordings:/recordings", "./keys:/keys:ro"]
    restart: unless-stopped
```

## Who asked

If your app sends who a call is for, every model call records it as `on_behalf_of`, always marked as not verified:

- OpenAI `safety_identifier` or `user`, and `metadata.user_id` (OpenAI and Anthropic) are read automatically.
- A header of your own: `--identity-header X-Helpdesk-Operator`, or `PANSOPHICAL_IDENTITY_HEADERS=X-Helpdesk-Operator` in a container. Credential headers such as `Authorization` are refused.

Prefer opaque IDs over emails or names: the value is written into the recording as sent.
