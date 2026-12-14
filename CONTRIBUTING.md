# Contributing to SipFleet

Thanks for helping. This guide gets you from clone to pull request.

## Setup

You need Go 1.26+, Node 22+ and, for the Asterisk test, Docker.

```sh
make web        # build the React app into web/dist
make build      # build bin/sipfleet with the UI inside
make test       # Go unit tests (race detector on), including the Lab end-to-end test
make test-web   # frontend type check and tests
make e2e        # bin/sipfleet against its built-in Lab, driven like a browser
```

Against Asterisk 24:

```sh
make pbx-up        # build and start the test server (host network)
make e2e-asterisk
make pbx-down
```

## How the code is organised

- `internal/bank`: the phones. All of them share one UDP SIP port; incoming
  calls are routed by the user part of the Request-URI.
- `internal/lab`: the built-in SIP server with test numbers.
- `internal/siplog`: the per-phone log of SIP messages, events and RTP.
- `internal/api`: HTTP API and the WebSocket that carries levels and audio.
- `internal/pjsip`: the `pjsip.conf` blocks.
- `web/`: the React grid. Level meters are drawn from one animation loop;
  audio runs in AudioWorklets in `web/public`.

## Commits and pull requests

- Use [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`, `fix:`, `docs:` and so on).
- Sign off every commit to certify the [Developer Certificate of Origin](https://developercertificate.org/): `git commit -s`.
- Keep pull requests focused, and make sure `make test test-web vet` passes.
