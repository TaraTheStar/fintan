# Limits

Used by one household. Read this before relying on it.

## Tried, and not tried

**Tried by hand:** Chromium and Firefox on a computer, and Firefox on one
Android phone, each with a hardware security key; Safari on an iPhone with
its built-in passkey, joined as a second device. Containers on one box:
commands, approved hosts, kept files, and a repository cloned over HTTPS.

**Not tried:** Safari on a Mac; Android's or a computer's built-in passkeys,
and a password manager's; coming back with a recovery key on a
new device; several people talking at
once against a real model server; a login or an SSH key used against a real
service; a task with a shell and a real model; a machine with SELinux, which
is expected to refuse the sockets containers are given; a notification on any
real phone, or through a real push service.

## Readable on the box's disk

So that tasks can run unattended, and reminders and alerts can arrive:

- personas, memory, "about me", reminders, the calendar and the links of outside
  calendars;
- the words and scripts of tasks, and the hosts people have approved;
- a copy of each secret a task was given, until the task or the secret is
  removed. Every other secret is sealed as conversations are.

Files in containers and in `/keep` are not sealed either. Conversations are,
with the pictures in them, and what can be seen of them is how many there are,
under which persona, how long and when, and how many pictures of what size.

## By decision

- A running box holds the keys of whoever is unlocked. Somebody who can read
  its memory, or change what it runs, reads what those people can.
- The operator can sign a person out and delete what they said, and cannot
  read it.
- People are separated by directory inside one process.
- Nothing slows requests to what anyone can reach without signing in:
  signing in, joining and opening a link. A passkey cannot be guessed, and
  how many challenges may be open at once is bounded, but a script on the
  network can make the box do that work as often as it likes.
- There is no way to remove a person.
- What a persona reads from the web is marked untrusted in its prompt; a
  prompt is not an enforcement. The guarded client refuses private
  addresses and the box's own networks.
- Words inside a picture reach the model as part of the picture, and nothing
  marks them as somebody else's except the prompt.
- A picture is read in a process of its own, with limits on its memory and
  time. That process runs as the same account as fintan.
- A notification goes through the browser's push service. It says only the
  kind of notice, encrypted to the browser; the service learns when the box
  sent one, and to which browser.
- An approved host can be sent anything the container holds. Where several
  sites share one front end, approving one is to some extent approving that
  front end.
- A container's disk is measured between commands, so a single command can
  fill the disk.
