<p align="center">
  <img src="docs/static/logo.svg" width="170" alt="fintan logo: a fish that is also an eye, with a gold iris">
</p>

<h1 align="center">fintan</h1>

A private assistant for the people of one household, running on a box they
own. Each person has their own personas, conversations and memory, and
nobody else on the box can read them. The model it talks to is one the
operator points it at.

- **People join with a passkey.** There are no passwords. Conversations are
  sealed with it.
- **Personas** with a memory of their own, **a calendar**, **reminders**, and
  **tasks** that run by themselves. A phone can be notified of each, with
  nothing of what was said on its lock screen.
- **Approvals.** What grants something, lasts, or destroys takes a touch of
  the passkey for that one action.
- **Code runs in containers only,** for the people the operator chooses, with
  no network but the hosts somebody approved.

It has been used by one household so far. What it has not been tried
against, and what it does not protect, is under [Limits](https://tarathestar.github.io/fintan/limits.html).

**Documentation: <https://tarathestar.github.io/fintan/>**

## Try it

Download the [latest release](https://github.com/TaraTheStar/fintan/releases) and write a `fintan.toml` that names a
model server:

```toml
[model]
endpoint = "http://localhost:8080/v1"
model = "default"
```

```sh
./fintan serve -config fintan.toml
```

It listens on this machine only, at `http://localhost:8377`, and prints the
link for the first person. To set it up for other people, see
[Run it for a household](https://tarathestar.github.io/fintan/household.html).

## Build

Go 1.27.5 or later, and Node 22 or later for the web UI.

```sh
make          # builds the web UI, then bin/fintan with it embedded
make check    # gofmt, vet, tests under the race detector
make fuzz     # each fuzz target for FUZZTIME (30s); CI runs them nightly
```

## Develop

Passkeys need a certificate the browser trusts, on localhost too.

```sh
make dev-cert   # a throwaway authority for localhost only, and a certificate, in ./dev
```

Import `dev/ca.pem` into your browser as an authority, then run the box with
`origin = "https://localhost:8443"`, `listen = "127.0.0.1:8443"`, and
`cert`/`key` pointing at `dev/cert.pem` and `dev/key.pem`. The authority
cannot vouch for any name but localhost, and its key is deleted as soon as
the certificate is made.

```sh
make e2e        # drives the binary in Chromium with a virtual passkey and a scripted model
```

The documentation is in [`docs/`](docs/). Preview it with
`hugo server --source docs`.

## Licence

AGPL-3.0-or-later. If you change fintan and others use your box, the licence
asks you to offer them your source: build with `make SOURCE=https://…`, and
the Settings page links to it. The licences of what the binary is built from
are in `THIRD-PARTY.txt` in a release, or from `make third-party`.
