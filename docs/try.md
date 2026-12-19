# Try it

On your own machine, with no certificate and nothing to set up but the model.

## What you need

- **A model server** that speaks the OpenAI API, such as `llama-server`.
- **A browser with a passkey.** A hardware security key is what it has been
  used with; see [Limits](limits.md#tried-and-not-tried).

## Get fintan

Download the archive for your machine from the
[latest release](https://github.com/TaraTheStar/fintan/releases), with `checksums.txt` beside it. There are builds for
Linux on `amd64` and `arm64`.

```sh
sha256sum --check --ignore-missing checksums.txt
tar -xzf fintan_*_linux_amd64.tar.gz
cd fintan_*_linux_amd64
```

To build it instead, see [the README](https://github.com/TaraTheStar/fintan#build).

## Run it

Write a `fintan.toml` that names the model:

```toml
[model]
endpoint = "http://localhost:8080/v1"
model = "default"
```

```sh
./fintan serve -config fintan.toml
```

It listens on this machine only, at `http://localhost:8377`, and nothing else
on the network can reach it. The first start prints a link. Whoever opens it
joins as the first person and the operator.

A passkey works only at the address it was made for. When you give the box a
name of its own, everybody joins again, so treat this one as a trial.
