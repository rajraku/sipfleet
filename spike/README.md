# SipFleet phase 0 spike

Question: can **emiago/sipgo + emiago/diago** host many registered SIP phones in one
process, on **one shared UDP SIP port**, with each phone getting its own incoming calls,
placing its own outbound calls, and carrying its own G.711 RTP?

**Answer: yes, with a small fix and no fork of diago.** Tested on 14 Dec 2026 with
diago v0.42.2, sipgo v1.7.5, Go 1.24, in Lab mode (up to 300 phones) and against
Asterisk 24.0.0 (up to 200 phones).

## The problem, reproduced

diago's `Register` puts the user agent's single name in every Contact. With 3 phones
on one port, the registrar ends up with:

```
2001 -> sip:sipfleet@127.0.0.1:5160
2002 -> sip:sipfleet@127.0.0.1:5160
2003 -> sip:sipfleet@127.0.0.1:5160
```

A call for 2002 arrives as `INVITE sip:sipfleet@...`, and nothing in it says which phone
it is for. Against Asterisk it fails even earlier: the REGISTER's From user is
`sipfleet`, so PJSIP logs "No matching endpoint found" and every phone gets 401.

## The fix (all through exported diago/sipgo fields)

| Where | What the spike does |
|---|---|
| REGISTER | `dg.RegisterTransaction(...)`, then edit `t.Origin` (exported): Contact user = extension, From and To = `sip:EXT@domain` |
| Incoming INVITE | one `diago` handler for all phones reads the Request-URI user (the Contact user the phone registered), falls back to the To user, and hands the call to that phone |
| Outbound INVITE | `dg.NewDialog(...)`, then set `d.UA.ContactHDR.Address.User` (exported) and pass a From header for the phone in `InviteClientOptions.Headers`; digest auth per phone via `Username`/`Password` |
| SIP log | the UDP socket is wrapped (`trace.Conn`) and given to `sipgo.Server.ServeUDP`; each datagram is filed under a phone by Request-URI/To/From user, then by Call-ID |

See `internal/bank/bank.go`.

## Results

`spike selftest` (Lab registrar/B2BUA and bank in one process, 127.0.0.1, 4 vCPU cloud VM, 5 s calls):

| Phones | Register all | Incoming routed right | Echo heard | Outbound 601 tone | Phone to phone | Peak CPU (lab+bank) | Peak RSS |
|---|---|---|---|---|---|---|---|
| 3 | 1 ms | 3/3 | 3/3 | 3/3 | 1/1 | 4% | 12 MB |
| 50 | 7 ms | 50/50 | 50/50 | 50/50 | 25/25 | 20% | 22 MB |
| 100 | 15 ms | 100/100 | 100/100 | 100/100 | 50/50 | 32% | 31 MB |
| 300 | 515 ms | 300/300 | 300/300 | 300/300 | 150/150 | 64% | 67 MB |

`spike bank` against Asterisk 24.0.0 (docker, host network; bank process only):

| Test | Result |
|---|---|
| 50 phones register (digest) | 50/50 in 23 ms |
| 50 phones call 600 (Echo) at once, each its own tone | 50/50 answered, 50/50 heard own tone; peak 26% CPU, 19 MB |
| 50 phones call 601 (Playtones 1000) | 50/50 heard 1 kHz |
| 25 phones call the other 25 via `Dial(PJSIP/...)` | 25/25, every callee matched by Request-URI user |
| Asterisk `channel originate PJSIP/EXT` to 8 phones | all routed to the right phone, all heard 1 kHz |
| 200 phones register, 200 concurrent echo calls, 10 s | 200/200; peak 58% of one core, 39 MB RSS |

CPU includes the spike's own tone generator and Goertzel check on every 20 ms frame.
Each call uses one RTP+RTCP port pair from `media.RTPPortStart..End` (set to 20000-29999 /
30000-39999 here). `go build -race` selftest with 10 phones: no data races reported.
The generated `pjsip_sipfleet.conf` (the plan's card layout) loaded and worked in Asterisk 24.

## Known gaps (none block the design)

1. **Contact in our 200 OK for incoming calls is still `sip:sipfleet@...`.** diago builds it
   from the UA name and the server dialog's UA is unexported. It works (ACK/BYE are matched
   by dialog ID, and the log files them by Call-ID), but it is untidy. Fix: a 2-line upstream
   PR (set the Contact user from the Request-URI, or an `AnswerOptions.Headers`), or a
   small patched copy.
2. **Bind a real IP, not 0.0.0.0.** Read in diago's `createClient`: with an unspecified bind
   IP it lets the client use port 0, which would send from a second socket. Not tested.
3. The Lab does not challenge INVITE (Asterisk does, and that path passed).
4. diago logs `RTCP writer stopped ... i/o timeout` when a call ends; harmless noise.
5. Not tested: NAT, TCP/TLS, re-REGISTER after 300 s expiry (QualifyLoop runs but runs
   were shorter), DTMF, the browser side (levels over WebSocket, push-to-talk).

## Run it

```sh
cd spike
go build -o spike ./cmd/spike

# Lab mode, no Asterisk: 50 phones, prints PASS/FAIL per check and phone 2001's SIP ladder
./spike selftest -n 50

# Asterisk 24 (needs Docker): phones 2001..2050, passwords sf-EXT-pass
./asterisk/run.sh 2050
./spike bank -server 127.0.0.1:5060 -listen 127.0.0.1:5080 -n 50 -echo 600 -tone 601 -pairs 8 -wait 30s
# while it waits, ring phones from Asterisk:
docker exec sipfleet-ast24 asterisk -rx "channel originate PJSIP/2041 extension tone@originate"
docker rm -f sipfleet-ast24
```

`-naive` on either command shows diago's default behaviour. `-v` prints debug logs.

## Layout

```
cmd/spike/         selftest and bank commands, CPU/RSS sampling
internal/bank/     the phone bank: one diago, N phones, per-phone identity, echo/tone calls
internal/lab/      Lab mode: digest registrar, 600 echo, 601 tone, B2BUA, Originate
internal/trace/    wrapped UDP socket, per-phone SIP log, text ladder
internal/tone/     G.711 tone generator, peak level, Goertzel tone check
asterisk/          Asterisk 24 config, pjsip generator, run script
```

Throwaway code: it answers the phase 0 question and is not the app's structure.
