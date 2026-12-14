# SipFleet

An open-source SIP phone bank: one Go service registers many SIP phones on
one shared port, and a web page shows them as a grid of cards with call
state, audio levels and push-to-talk.

Status: early. The `spike/` folder holds the phase 0 test, which showed that
200 phones on one UDP port can each register with Asterisk 24 and get their
own calls. See [spike/README.md](spike/README.md).

## Browser audio needs a secure page

Push-to-talk, the mic picker, the per-phone speaker picker and choosing where
Listen plays all need the page to be opened on `localhost` or over HTTPS.
Browsers hide these features on a plain `http://` address from another PC.

- Same PC: open `http://localhost:8080`, nothing to set up.
- Another PC: use an SSH tunnel, a local certificate (mkcert) or a reverse
  proxy such as Caddy.

Details and examples: [docs/https.md](docs/https.md). (Planned: the web UI
does not exist yet.)
