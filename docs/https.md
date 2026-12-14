# Browser audio needs a secure page

> **Status:** v0.1 has push-to-talk and the mic picker, and shows a banner
> when the page isn't a secure context. The per-phone speaker picker is
> planned for v0.2.

## The rule

Browsers only give a page access to audio devices when the page is a
**secure context**: `https://…`, or `http://localhost` / `http://127.0.0.1`
on the same machine. On a plain `http://` address from another PC, the
browser hides these features completely.

SipFleet's web UI relies on them for:

| Feature | Browser API | Needs a secure page |
| --- | --- | --- |
| Push-to-talk (send your mic to chosen phones) | `getUserMedia` | Yes |
| Mic picker | `enumerateDevices` (names only after mic permission) | Yes |
| Speaker picker per phone, speaker groups (v0.2) | `HTMLMediaElement.setSinkId` | Yes |
| Listen (hear a phone's audio) | Web Audio + WebSocket | Plays on the default speaker without HTTPS, but picking a speaker needs HTTPS |

Picking a speaker works in Chrome and Edge, Firefox 116 and later, and
Safari 18.4 and later. Device names show only after the user allows the
microphone, which push-to-talk asks for anyway.

## Ways to run it

### 1. On the same PC (no setup)

Open `http://localhost:8080`. Localhost counts as secure, so everything works.

### 2. From another PC, quickest: an SSH tunnel

On the PC with the browser:

```sh
ssh -L 8080:localhost:8080 user@sipfleet-host
```

Then open `http://localhost:8080` there. The browser sees localhost, so no
certificate is needed.

### 3. From another PC on your network: a local certificate with mkcert

On the SipFleet host:

```sh
mkcert -install
mkcert sipfleet.lan 192.168.1.20 localhost
# writes sipfleet.lan+2.pem and sipfleet.lan+2-key.pem
```

Then start SipFleet with that certificate:

```sh
SIPFLEET_LISTEN=0.0.0.0:8443 SIPFLEET_TLS=sipfleet.lan+2.pem,sipfleet.lan+2-key.pem ./bin/sipfleet
```

For a quick try without mkcert, `SIPFLEET_TLS=auto` makes a self-signed
certificate in the data folder. The browser warns once; accept it and the
page counts as secure.

Each PC that opens the page must trust mkcert's root certificate: copy
`rootCA.pem` from the folder `mkcert -CAROOT` prints and import it into that
PC's trust store (or the browser's).

### 4. Behind a reverse proxy: Caddy

Keep SipFleet on plain HTTP on the host and let Caddy add HTTPS. Example
`Caddyfile`:

```
https://192.168.1.20 {
    tls internal
    reverse_proxy localhost:8080
}
```

`tls internal` makes Caddy issue its own certificate. Other PCs must trust
Caddy's local root (`~/.local/share/caddy/pki/authorities/local/root.crt` on
Linux). `reverse_proxy` passes WebSockets through, which the audio streams
use. With a real domain name, Caddy can get a public certificate instead and
nothing needs to be imported.

### For a quick test only: a Chrome flag

In Chrome, `chrome://flags/#unsafely-treat-insecure-origin-as-secure` can mark
one `http://` address as secure. It is per browser and meant for testing, so
don't rely on it for daily use.

## Not affected

SIP and RTP between SipFleet and Asterisk do not go through the browser, so
this rule does not change them.
