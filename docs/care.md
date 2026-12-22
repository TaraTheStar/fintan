# Looking after it

## Back up

fintan makes no backups. Everything is in `data_dir`, except what people keep
in `/keep`: a podman volume for each person and for each task given one,
held by the account that starts the containers. Stop fintan, and
`fintan containers` too if a second account runs it, then copy both:

```sh
sudo systemctl stop fintan
account=fintan    # or the account that runs `fintan containers`
as_account() { (cd / && sudo -u "$account" -H podman "$@"); }

mkdir -m 0700 fintan-backup
sudo tar -C /var/lib/fintan -czpf fintan-backup/data.tar.gz .
for v in $(as_account volume ls -q --filter label=fintan.box); do
  as_account volume inspect --format '--label fintan.box={{index .Labels "fintan.box"}} --label fintan.person={{index .Labels "fintan.person"}} --opt o={{index .Options "o"}}' "$v" > "fintan-backup/$v.args"
  as_account volume export "$v" > "fintan-backup/$v.tar"
done

sudo systemctl start fintan
```

Without `[containers]` there are no volumes; leave the loop out. Each
volume's `.args` file is how it was made: whose it is, and which of the
account's subordinate users own it.

Stopping first matters: a copy of a database in use can be incomplete. To
restore, stop fintan, move the old directory aside, unpack the copy at the
same path, owned by fintan's account, and put the volumes back before
starting it again, with `account` and `as_account` set as above:

```sh
sudo systemctl stop fintan
sudo mv /var/lib/fintan /var/lib/fintan.old
sudo install -d -m 0700 -o fintan -g fintan /var/lib/fintan
sudo tar -C /var/lib/fintan -xzpf fintan-backup/data.tar.gz
for args in fintan-backup/*.args; do
  [ -e "$args" ] || continue
  v=$(basename "$args" .args)
  as_account volume create --ignore $(cat "$args") "$v"
  as_account volume import "$v" - < "fintan-backup/$v.tar"
done
sudo systemctl start fintan
```

Start it with the same version or a newer one: an older fintan refuses a
database a newer one has written. Passkeys go on working as long as the
address is the same. Each volume is made from its `.args` before anything
goes into it: one made by the import alone belongs to nobody, and its person
could no longer write there. A volume still on the box keeps what was added
since, beside what is put back. The account needs as many subordinate users
as it had, since each person's volume belongs to their share of them.

Keep the copy as safe as the box. What is readable on the box's disk, listed
under [Limits](limits.md), is readable in it, and what somebody deletes
afterwards is still there.

`/work` is part of a conversation's container, which goes when the
conversation ends, and is not in the copy. Copy anything there that matters
by downloading it in the page.

## Upgrade

A new version may change how the data is stored when it first starts, and that
cannot be undone: an older fintan refuses a database a newer one has written.
So take a copy first, as above, and then replace the binary:

```sh
sudo systemctl stop fintan
sudo install -m 0755 fintan /usr/local/bin/fintan
sudo systemctl start fintan
```

If you run `fintan containers` under a second account, restart that as well: it
is the same binary. A page left open says that fintan was updated.

fintan refuses to start on a setting it does not know. To try a configuration,
or the one you have with a new binary, before stopping the one that runs:

```sh
./fintan check-config -config /etc/fintan/fintan.toml
```

It reads the file and changes nothing, and says why if it would not start.

## When somebody is locked out

**Somebody who has lost every device** is given a new one by the operator, from
the **People** page. **The operator** does it on the machine itself:

```sh
sudo -u fintan fintan recover-link -person NAME
```

Either way the link gives them a device, and not what they said. That comes
back only with the recovery key, if they chose to keep one. Somebody who chose
to keep none starts again: conversations and secrets are deleted, and memory,
"about me", reminders and tasks stay.

Somebody who kept a recovery key cannot start again. The link is made by the
operator, and if it could also delete everything and begin anew, whoever opened
it would hold that person's account. So a recovery key that is lost along with
every device leaves nothing that opens the account: keep the key somewhere a
lost phone does not take with it.

## When the certificate runs out

fintan reads its certificate again when the files change, so whatever renews it
needs only to write them in place. The sign-in page warns from two weeks before
the one it is serving runs out.

## A certificate from a P-256 authority

From 15 March 2027, Chrome and Edge stop trusting a certificate whose chain has
a certificate authority's key on P-256, and Firefox and Safari are reported to
follow. A browser then refuses the box as it would one with no certificate,
and nobody can sign in. Let's Encrypt is not affected: its ECDSA chain is
signed with P-384 keys, and its RSA chain with RSA.

To see what a certificate's chain uses, point this at the file the box serves
(the full chain, which `cert` names in the configuration):

```sh
openssl crl2pkcs7 -nocrl -certfile fullchain.pem |
  openssl pkcs7 -print_certs -text -noout | grep -E 'Subject:|Issuer:|NIST CURVE'
```

The first certificate is the box's own; every one after it is an authority's,
and none of those should say `P-256`. The last `Issuer:` names the root, which
is not in the file: if it is not one of Let's Encrypt's, look up its key with
the authority. Should any be P-256, get a certificate from an authority whose
chain is not, before that date.

## See what it is doing

```sh
journalctl -u fintan -f
```

## When answers are slow

Under each answer is how long the model server took to start and how fast it
wrote; open it for where the rest of the time went. A long start with little
of it spent reading is the model loading, or the model server busy with
something else. Slow writing is the model itself.

While a turn waits, the bar says "Waiting for the model server" until the
first word arrives. If nothing comes within `first_reply` under `[model]`, ten
minutes unless set, the turn is given up and the page says so. Look at the
model server then: whether it is running, and what its own log says.
