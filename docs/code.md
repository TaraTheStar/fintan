# Running code

A box runs no code until the operator configures containers, and then only
for the people the operator allows, each with a passkey. Their personas get
a shell. Nothing a persona runs, runs outside a container.

- **One container for each conversation,** kept until the conversation ends.
  It is stopped while idle, and its files removed after thirty days unused.
  It sees no conversation, memory or calendar; only what the persona or its
  person puts in it.
- **No network to begin with.** The persona asks for the hosts it needs, its
  person approves them by name, and the approval is for that conversation.
  Addresses on the home network are refused whatever is approved.
- **Files.** A person can attach a file, and download a file or a folder.
  What is put in `/keep` is there in their later conversations. Where the model
  can see, the persona can look at a picture in either, one a command made
  among them, and its person is shown what it looked at.
- **Tasks can run code too:** a script whose text is shown in the approval,
  or a shell for the persona, which can look at pictures too. The hosts are fixed by the approval and each
  run starts in a new container.

## Secrets

Secrets are kept in Settings and handed to a conversation or a task by
an approval. How one is kept decides who can read it:

| | Used for | Can the model read it? |
|---|---|---|
| **A login** | One HTTPS host: a token, a password, a header or a client certificate | No. The box adds it to the request, outside the container. A host that repeats it in its answer would show it. |
| **An SSH key** | One user at one host, git included | No. The box makes the key and signs with it. Its person adds the public half at the host. |
| **A variable** | Whatever fits neither | Yes, in a conversation or a task with a shell. It can be sent to any host that container reaches, and the approval says so. |

For a host with a login, the box opens the encrypted connection and reads
both directions. It does the same for a program that asks the box to fetch an
`https://` address for it, as the small `wget` in Alpine does, and checks the
host's certificate itself. Everything else, `curl` and `git` included, stays
encrypted from end to end. A
persona steered by a hostile page can misuse what it was given while it has
it, so give a task a script in preference to a shell where a secret is
involved.

## Turn it on

Set `[containers]` in fintan's configuration. It needs rootless podman and a
range of subordinate users.

On a household's box, have a second account start the containers, with
`fintan containers` and the same configuration file. Whoever holds podman can
put any file of their account's in a container, so it is better not held by the
account that faces the network.
[`fintan.example.toml`](https://github.com/TaraTheStar/fintan/blob/main/fintan.example.toml)
describes both arrangements, and the limits on memory, processors, time and
disk.

That second account is needed if fintan runs from
[the unit described here](household.md#start-it), which holds it to its own
directory and lets it start no containers itself.

Turning it on gives it to nobody. The operator then chooses who may run code,
on the **People** page.
