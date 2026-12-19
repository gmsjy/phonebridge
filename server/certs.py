"""自签 HTTPS 证书生成。

手机浏览器只在安全上下文（https 或 localhost）里开放麦克风权限，
局域网 IP 走 http 会被拒绝，所以必须用 https。这里用 cryptography
生成一张带 SAN 的自签证书，首次访问时手机点"高级 → 继续前往"即可。
"""

from __future__ import annotations

import datetime as dt
import ipaddress
import socket
from pathlib import Path

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import rsa
from cryptography.x509.oid import NameOID


def lan_ip() -> str:
    """探测本机在局域网里的 IP。

    用 UDP 连一下网关地址拿出口网卡 IP，不真正发包。
    """
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        sock.connect(("8.8.8.8", 80))
        return sock.getsockname()[0]
    except OSError:
        return "127.0.0.1"
    finally:
        sock.close()


def ensure_cert(cert_dir: Path, host: str | None = None) -> tuple[Path, Path]:
    """确保证书存在，返回 (证书路径, 私钥路径)。

    证书里包含 localhost、127.0.0.1 和当前 host。若已有证书不覆盖
    当前 host 或已经过期，则重新生成，避免换网络后 SAN 不匹配。
    """
    cert_dir.mkdir(parents=True, exist_ok=True)
    cert_path = cert_dir / "cert.pem"
    key_path = cert_dir / "key.pem"
    host = host or lan_ip()

    if cert_path.exists() and key_path.exists():
        try:
            cert = x509.load_pem_x509_certificate(cert_path.read_bytes())
            now = dt.datetime.now(dt.timezone.utc)
            san = cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value
            names = set(san.get_values_for_type(x509.DNSName))
            names.update(str(ip) for ip in san.get_values_for_type(x509.IPAddress))
            if cert.not_valid_after_utc > now and host in names:
                return cert_path, key_path
        except Exception:
            # 证书损坏或格式不兼容时重新生成，避免服务无法启动。
            pass

    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)

    alt_names: list[x509.GeneralName] = [
        x509.DNSName("localhost"),
        x509.IPAddress(ipaddress.IPv4Address("127.0.0.1")),
    ]
    try:
        alt_names.append(x509.IPAddress(ipaddress.ip_address(host)))
    except ValueError:
        alt_names.append(x509.DNSName(host))

    now = dt.datetime.now(dt.timezone.utc)
    subject = x509.Name(
        [
            x509.NameAttribute(NameOID.COUNTRY_NAME, "CN"),
            x509.NameAttribute(NameOID.ORGANIZATION_NAME, "PhoneAudioBridge"),
            x509.NameAttribute(NameOID.COMMON_NAME, host),
        ]
    )

    cert = (
        x509.CertificateBuilder()
        .subject_name(subject)
        .issuer_name(subject)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - dt.timedelta(days=1))
        .not_valid_after(now + dt.timedelta(days=825))
        .add_extension(x509.SubjectAlternativeName(alt_names), critical=False)
        .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
        .sign(key, hashes.SHA256())
    )

    key_path.write_bytes(
        key.private_bytes(
            encoding=serialization.Encoding.PEM,
            format=serialization.PrivateFormat.TraditionalOpenSSL,
            encryption_algorithm=serialization.NoEncryption(),
        )
    )
    cert_path.write_bytes(cert.public_bytes(serialization.Encoding.PEM))

    return cert_path, key_path
