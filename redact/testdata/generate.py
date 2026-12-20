"""Regenerate the synthetic v0.19.0 equivalence corpus."""
from pathlib import Path

lines = ['Source: synthetic credential shapes from the v0.19.0 rules; no real credentials.', 'Regeneration command: python3 redact/testdata/generate.py', 'ordinary build completed with no credentials', '', 'postgres://user:synthetic-password@localhost/db', 'https://ghp_synthetic@localhost/path', 'postgres://ghp_synthetic:synthetic-password@localhost/db', 'postgres://:synthetic-password@localhost/db', 'password=synthetic sslpassword=synthetic PASSWORD=synthetic', 'https://localhost/?token=synthetic&access_token=synthetic', 'token=synthetic', 'Bearer synthetic.token+/== bEaReR synthetic-other', 'https://user:synthetic@localhost/?token=synthetic Bearer synthetic', 'http://host:8080/path contact synthetic@example.test']
lines += ['paſſword=synthetic', 'ſſlpaſſword=synthetic', '?toKen=synthetic', '&acceſſ_toKen=synthetic', 'PAſSWORD=synthetic ?TOKEN=synthetic', 'clean Unicode: ſ K café', 'paſword=synthetic ?toKe=synthetic']
lines += ["x" * 66000, "x" * 66000 + " Bearer synthetic"]
Path(__file__).with_name("corpus.txt").write_text("\n".join(lines) + "\n")
