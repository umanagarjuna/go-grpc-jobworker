#!/bin/bash
# Generate test certificates for the job worker service
# 
# This script generates:
# - CA certificate and key
# - Server certificate and key
# - Client certificates for each role (admin, user, viewer)
#
# NOTE: These certificates are for testing only. In production, use a proper
# certificate authority and follow your organization's security policies.

set -e

CERTS_DIR="${CERTS_DIR:-./certs}"
DAYS=365

# Certificate subject fields
COUNTRY="US"
STATE="California"
LOCALITY="San Francisco"
ORG="JobWorker"

# Create certs directory
mkdir -p "$CERTS_DIR"
cd "$CERTS_DIR"

echo "Generating CA certificate..."
# Generate CA private key (ECDSA P-384 for strong security)
openssl ecparam -name secp384r1 -genkey -out ca.key

# Generate CA certificate
openssl req -new -x509 -sha384 -days $DAYS -key ca.key -out ca.crt \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=JobWorker CA"

echo "Generating server certificate..."
# Generate server private key
openssl ecparam -name secp384r1 -genkey -out server.key

# Generate server CSR
openssl req -new -sha384 -key server.key -out server.csr \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=jobworker"

# Create server certificate extensions
cat > server.ext << EOF
authorityKeyIdentifier=keyid,issuer
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=@alt_names

[alt_names]
DNS.1=localhost
DNS.2=jobworker
IP.1=127.0.0.1
IP.2=::1
EOF

# Sign server certificate
openssl x509 -req -sha384 -days $DAYS -in server.csr -CA ca.crt -CAkey ca.key \
    -CAcreateserial -out server.crt -extfile server.ext

echo "Generating admin client certificate..."
# Admin certificate
openssl ecparam -name secp384r1 -genkey -out admin.key
openssl req -new -sha384 -key admin.key -out admin.csr \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=admin@jobworker"

cat > client.ext << EOF
authorityKeyIdentifier=keyid,issuer
basicConstraints=CA:FALSE
keyUsage=digitalSignature
extendedKeyUsage=clientAuth
EOF

openssl x509 -req -sha384 -days $DAYS -in admin.csr -CA ca.crt -CAkey ca.key \
    -CAcreateserial -out admin.crt -extfile client.ext

echo "Generating user client certificates..."
# User certificate: user-alice
openssl ecparam -name secp384r1 -genkey -out user-alice.key
openssl req -new -sha384 -key user-alice.key -out user-alice.csr \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=user-alice@jobworker"

openssl x509 -req -sha384 -days $DAYS -in user-alice.csr -CA ca.crt -CAkey ca.key \
    -CAcreateserial -out user-alice.crt -extfile client.ext

# User certificate: user-bob
openssl ecparam -name secp384r1 -genkey -out user-bob.key
openssl req -new -sha384 -key user-bob.key -out user-bob.csr \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=user-bob@jobworker"

openssl x509 -req -sha384 -days $DAYS -in user-bob.csr -CA ca.crt -CAkey ca.key \
    -CAcreateserial -out user-bob.crt -extfile client.ext

echo "Generating viewer client certificate..."
# Viewer certificate
openssl ecparam -name secp384r1 -genkey -out viewer.key
openssl req -new -sha384 -key viewer.key -out viewer.csr \
    -subj "/C=$COUNTRY/ST=$STATE/L=$LOCALITY/O=$ORG/CN=viewer@jobworker"

openssl x509 -req -sha384 -days $DAYS -in viewer.csr -CA ca.crt -CAkey ca.key \
    -CAcreateserial -out viewer.crt -extfile client.ext

# Create a default client certificate (symlink to admin for convenience)
ln -sf admin.crt client.crt
ln -sf admin.key client.key

# Cleanup CSR and extension files
rm -f *.csr *.ext *.srl

echo ""
echo "Certificates generated successfully in $CERTS_DIR/"
echo ""
echo "Files created:"
echo "  CA:       ca.crt, ca.key"
echo "  Server:   server.crt, server.key"
echo "  Admin:    admin.crt, admin.key"
echo "  Users:    user-alice.crt, user-alice.key"
echo "            user-bob.crt, user-bob.key"
echo "  Viewer:   viewer.crt, viewer.key"
echo "  Default:  client.crt, client.key (symlinks to admin)"
echo ""
echo "Note: These certificates are for testing only!"
