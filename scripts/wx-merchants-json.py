#!/usr/bin/env python3
"""Assemble OC_WX_MERCHANTS from the discrete OC_WX_* variables in .env.

Why this exists: the private key and the WeChat Pay public key are multi-line
PEM blobs. Pasting them into a single-line JSON env var by hand is error-prone
and leaks them into shell history. Instead the operator points at files on disk
and this script builds the JSON at startup.

Prints the JSON on stdout when the configuration is complete, prints nothing
when it is absent (the gateway then stays in dev-payment mode), and exits
non-zero with a message on stderr when a field is present but unusable.
"""
import base64
import json
import os
import sys

TENANT = os.environ.get("OC_WX_TENANT", "T1").strip() or "T1"


def env(name):
    return os.environ.get(name, "").strip()


def read_file(path, label):
    try:
        with open(path, "r", encoding="utf-8") as handle:
            return handle.read()
    except OSError as exc:
        sys.exit(f"wx-merchants: cannot read {label} at {path}: {exc}")


def pem_to_der_b64(path):
    text = read_file(path, "platform certificate")
    if "-----BEGIN" not in text:
        # Already DER: accept as-is and re-encode for transport.
        try:
            with open(path, "rb") as handle:
                return base64.b64encode(handle.read()).decode("ascii")
        except OSError as exc:
            sys.exit(f"wx-merchants: cannot read cert at {path}: {exc}")
    body = []
    inside = False
    for line in text.splitlines():
        if line.startswith("-----BEGIN"):
            inside = True
            continue
        if line.startswith("-----END"):
            break
        if inside:
            body.append(line.strip())
    try:
        der = base64.b64decode("".join(body))
    except Exception as exc:  # noqa: BLE001 - surface as config error
        sys.exit(f"wx-merchants: platform certificate is not valid PEM: {exc}")
    return base64.b64encode(der).decode("ascii")


def main():
    mch_id = env("OC_WX_MCH_ID")
    serial_no = env("OC_WX_SERIAL_NO")
    key_path = env("OC_WX_PRIVATE_KEY_PATH")
    api_v3 = env("OC_WX_APIV3_KEY")

    required = {
        "OC_WX_MCH_ID": mch_id,
        "OC_WX_SERIAL_NO": serial_no,
        "OC_WX_PRIVATE_KEY_PATH": key_path,
        "OC_WX_APIV3_KEY": api_v3,
    }
    missing = [name for name, value in required.items() if not value]
    if len(missing) == 4:
        # Nothing configured at all: legitimate dev mode, stay silent.
        return
    if missing:
        sys.exit("wx-merchants: incomplete config, missing " + ", ".join(missing))
    if len(api_v3) != 32:
        sys.exit(f"wx-merchants: OC_WX_APIV3_KEY must be 32 bytes, got {len(api_v3)}")

    cfg = {
        "mchId": mch_id,
        "serialNo": serial_no,
        "apiV3Key": api_v3,
        "privateKeyPem": read_file(key_path, "merchant private key"),
    }

    public_id = env("OC_WX_PUBLIC_KEY_ID")
    public_path = env("OC_WX_PUBLIC_KEY_PATH")
    if public_id or public_path:
        if not (public_id and public_path):
            sys.exit("wx-merchants: OC_WX_PUBLIC_KEY_ID and "
                     "OC_WX_PUBLIC_KEY_PATH must be set together")
        cfg["publicKeyId"] = public_id
        cfg["publicKeyPem"] = read_file(public_path, "WeChat Pay public key")

    cert_path = env("OC_WX_PLATFORM_CERT_PATH")
    if cert_path:
        cfg["platformCertDer"] = pem_to_der_b64(cert_path)

    if "publicKeyId" not in cfg and "platformCertDer" not in cfg:
        sys.exit("wx-merchants: neither public key nor platform certificate "
                 "configured; callbacks could not be verified")

    print(json.dumps({TENANT: cfg}, ensure_ascii=False, separators=(",", ":")))


if __name__ == "__main__":
    main()
