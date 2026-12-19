# Run it for a household

For other people to use it, fintan needs a machine that stays on and a name of
its own. It serves HTTPS itself.

## What you need

- **A model server** it can reach, such as `llama-server`.
- **A domain you own,** with a name under it for the box. Choose the name with
  care: passkeys are bound to it, and changing it later means everybody joins
  again.
- **A certificate for that name,** kept current by a program such as lego or
  certbot. fintan does not issue one. It reads the files again when they
  change, without a restart.

## Install it

Get the binary as in [Try it](try.md#get-fintan), then give fintan an account
of its own. Everything the box keeps is in that account's directory, and
nobody else on the machine needs to read it.

```sh
sudo install -m 0755 fintan /usr/local/bin/fintan
sudo useradd --system --create-home --home-dir /var/lib/fintan \
  --shell /usr/sbin/nologin fintan
sudo chmod 700 /var/lib/fintan
sudo install -D -m 0644 fintan.example.toml /etc/fintan/fintan.toml
```

Edit `/etc/fintan/fintan.toml`. The example describes every setting; these are
the ones to change:

- `origin`, the address people will type, and `listen`, the port;
- `cert` and `key`, which fintan's account must be able to read;
- `endpoint` and `model`, and `context_window`, so that a long conversation is
  condensed before it outgrows the model.

## Start it

As `/etc/systemd/system/fintan.service`:

```ini
[Unit]
Description=fintan
After=network-online.target
Wants=network-online.target

[Service]
User=fintan
ExecStart=/usr/local/bin/fintan serve -config /etc/fintan/fintan.toml
Restart=on-failure
RestartSec=3
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ReadWritePaths=/var/lib/fintan
# Only for a port below 1024, such as 443.
AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now fintan
```

## Let people in

Print the link for the first person, who becomes the operator:

```sh
sudo -u fintan fintan setup-link
```

It works once. Asking again makes a new link and ends the one before. After
that the operator invites the others from the **People** page, each with a link
of their own.

## More to turn on

Each is optional, and described in
[`fintan.example.toml`](https://github.com/TaraTheStar/fintan/blob/main/fintan.example.toml):

- **Web search,** through a SearXNG instance, under `[search]`. Without it a
  persona can read a page it is given the address of, and cannot search.
- **More models** to choose between, under `[[models]]`. One marked
  `restricted` is the operator's alone until they offer it to a person.
- **Pictures,** with `images = true` under `[model]`, and under each of
  `[[models]]` it is true of. Set it only for a model that takes images.
- **Running code,** under `[containers]`. See
  [Running code](code.md#turn-it-on).
