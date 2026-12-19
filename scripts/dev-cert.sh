#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Makes a throwaway certificate authority and a certificate for localhost,
# for developing against a browser. Passkeys work only on a page the browser
# trusts, so development needs a certificate too.
#
# The authority is name-constrained to localhost: even if its key leaked and
# somebody had been talked into trusting it, it could not vouch for any real
# site. The files land in ./dev, which git ignores. fintan itself knows
# nothing about any of this; it is pointed at the two files like any other
# certificate.
set -eu

dir="${1:-dev}"
mkdir -p "$dir"
cd "$dir"
umask 077

if [ -f cert.pem ] && [ -f key.pem ] && openssl x509 -in cert.pem -noout -checkend 86400 >/dev/null 2>&1; then
    echo "dev certificate in $dir is still good"
else
    openssl ecparam -name prime256v1 -genkey -noout -out ca-key.pem
    cat > ca.cnf <<CNF
[req]
distinguished_name = dn
x509_extensions = v3
prompt = no
[dn]
CN = fintan development (localhost only)
[v3]
basicConstraints = critical, CA:TRUE, pathlen:0
keyUsage = critical, keyCertSign
nameConstraints = critical, permitted;DNS:localhost, permitted;IP:127.0.0.1/255.255.255.255, permitted;IP:0:0:0:0:0:0:0:1/ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff
CNF
    openssl req -x509 -new -key ca-key.pem -sha256 -days 30 -config ca.cnf -out ca.pem

    openssl ecparam -name prime256v1 -genkey -noout -out key.pem
    cat > leaf.cnf <<CNF
[req]
distinguished_name = dn
prompt = no
[dn]
CN = localhost
[v3]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature
extendedKeyUsage = serverAuth
subjectAltName = DNS:localhost, IP:127.0.0.1, IP:::1
CNF
    openssl req -new -key key.pem -config leaf.cnf -out leaf.csr
    openssl x509 -req -in leaf.csr -CA ca.pem -CAkey ca-key.pem -CAcreateserial \
        -sha256 -days 30 -extfile leaf.cnf -extensions v3 -out leaf.pem 2>/dev/null
    cat leaf.pem ca.pem > cert.pem
    # The authority's key has done its one job.
    rm -f ca-key.pem ca.cnf leaf.cnf leaf.csr ca.srl
    echo "made a dev certificate in $dir, good for 30 days"
fi

# The fingerprint a browser can be told to accept for this one certificate,
# without trusting the authority anywhere on the machine:
#   chromium --ignore-certificate-errors-spki-list=<this>
openssl x509 -in leaf.pem -pubkey -noout | openssl pkey -pubin -outform der 2>/dev/null \
    | openssl dgst -sha256 -binary | openssl base64 > spki.txt
echo "certificate: $dir/cert.pem  key: $dir/key.pem  fingerprint: $(cat spki.txt)"
