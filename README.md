# SipFleet

An open-source SIP phone bank. One Go service registers many SIP phones on
one shared port, and a web page shows them as a grid of cards: registration,
call state, a live audio level meter, Listen, and push-to-talk from your PC
mic. Each card shows the `pjsip.conf` block Asterisk needs for that phone,
and keeps a log of every SIP message, call event and RTP report.

It speaks plain SIP (PJSIP on the Asterisk side), not ARI. A built-in Lab
server with test numbers lets you try everything without Asterisk.

Status: v0.1, early. UDP and G.711 only. See [What's not done yet](#whats-not-done-yet).

## Run it

You need Go 1.26+ and Node 22+.

```sh
git clone https://github.com/rajraku/sipfleet && cd sipfleet
make web build
SIPFLEET_ADMIN_PASSWORD='pick-something-long' ./bin/sipfleet
```

Open http://localhost:8080, sign in as `admin` with that password, then
choose your own. You'll see four Lab phones (2001 to 2004) already
registered. Call 601 from one and press Listen to hear the tone.

Or put the password in a `.env` file (see [.env.example](.env.example)) and
run `./bin/sipfleet`.

With Docker (SIP needs host networking):

```sh
docker build -t sipfleet .
docker run -d --name sipfleet --network host -v sipfleet-data:/data \
  -e SIPFLEET_ADMIN_PASSWORD='pick-something-long' sipfleet
```

## Lab test numbers

| Number | What it does |
| --- | --- |
| 600 | Echo: you hear what you send (try push-to-talk) |
| 601 | 1 kHz tone |
| 602 | A short tune, then hangs up |
| 603 | DTMF echo: sends back each digit you press, and the phone's log shows it |
| 800 | Conference room: every phone that calls it hears the others |
| 486 | Busy |
| Another phone's number | Rings that phone |

## Use it with Asterisk

1. Add your Asterisk under **Servers** (host and SIP port).
2. Set `SIPFLEET_SIP_HOST` to the IP address of the SipFleet machine that
   Asterisk can reach (the default, 127.0.0.1, only works on one machine).
3. **Add phones** on that server. "How many" makes a run of numbers, such as
   3001 to 3100. Passwords are random unless you set one.
4. **Download pjsip.conf** gives every phone's block in one file. Save it as
   `/etc/asterisk/pjsip_sipfleet.conf`, add this line to `pjsip.conf`, and
   run `asterisk -rx "pjsip reload"`:

   ```
   #include pjsip_sipfleet.conf
   ```

   Asterisk must be able to read the file. Each card's **pjsip.conf** link
   shows one phone's block if you'd rather paste them in.
5. The phones' default context is `from-sipfleet`. Add it to
   `extensions.conf`, or change the context per phone.

[deploy/asterisk](deploy/asterisk) has the Asterisk 24 test server the CI
uses, with test numbers like the Lab's (`make pbx-up`).

## Audio in the browser

- **Listen** on a card plays what that phone hears. Listen to several at
  once, with volume, mute and solo per phone.
- **Hold to talk** sends your mic into that phone's call. Select several
  cards and hold Space to talk into all of them.
- Pick the mic in the top bar.

Push-to-talk and the mic picker need the page to be on `localhost` or HTTPS.
From another PC, use an SSH tunnel, `SIPFLEET_TLS=auto`, mkcert or a reverse
proxy: see [docs/https.md](docs/https.md).

## Settings

Environment variables (or a `.env` file). Only the admin password is needed.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SIPFLEET_ADMIN_PASSWORD` | | First sign-in password for `admin` |
| `SIPFLEET_LISTEN` | `127.0.0.1:8080` | Web page address |
| `SIPFLEET_TLS` | `off` | `auto` (self-signed) or `cert.pem,key.pem` |
| `SIPFLEET_SIP_HOST` | `127.0.0.1` | IP address the phones use for SIP and RTP |
| `SIPFLEET_SIP_PORT` | `5080` | The one UDP port all phones share |
| `SIPFLEET_RTP_PORTS` | `10000-10999` | RTP port range (one port per call) |
| `SIPFLEET_LAB` | `on` | Built-in Lab server |
| `SIPFLEET_LAB_PORT` | `5070` | Lab server's UDP port |
| `SIPFLEET_DATA_DIR` | `./data` | Database and secret key |
| `SIPFLEET_SECRET_KEY` | | Key for stored phone passwords; made and saved on first start if empty |
| `SIPFLEET_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

## Develop

```sh
make help          # every target
make test          # Go tests, including a full Lab end-to-end test
make test-web      # frontend type check and tests
make e2e           # the binary against its Lab, driven like a browser
make pbx-up e2e-asterisk pbx-down   # the same test against Asterisk 24 in Docker
```

For UI work, run `./bin/sipfleet` with `SIPFLEET_DEV_ORIGINS=localhost:5173`
and `cd web && npm run dev`.

The `spike/` folder keeps the phase 0 test that showed 200 phones on one UDP
port can each register with Asterisk 24 and get their own calls.

## What's not done yet

- Not yet tried by a person in a real browser: audio playback, push-to-talk
  and the level meters are covered by tests that speak the same WebSocket
  protocol, not by a browser.
- UDP only (no TCP or TLS for SIP), G.711 only, no NAT traversal beyond the
  `pjsip.conf` NAT options.
- Planned for v0.2: a speaker picker per phone, speaker groups and left/right
  panning.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
