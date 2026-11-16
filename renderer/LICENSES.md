# Dependency and font inventory

The Python versions below come from the installed locked distributions. Full upstream notices remain in the image under `/opt/renderer/venv/lib/python3.13/site-packages/*dist-info/`. The hash locks cover distribution files; the runtime manifest records selected versions. This inventory does not replace the accompanying license texts.

| Runtime distribution | Version | Declared license |
| --- | --- | --- |
| attrs | 26.1.0 | MIT |
| brotli | 1.2.1 | MIT |
| cffi | 2.1.1 | MIT-0 |
| cssselect2 | 0.10.1 | BSD-3-Clause |
| fonttools | 4.68.0 | MIT |
| Jinja2 | 3.1.6 | BSD-3-Clause |
| jsonschema | 4.26.0 | MIT |
| jsonschema-specifications | 2025.9.1 | MIT |
| MarkupSafe | 3.0.4 | BSD-3-Clause |
| pillow | 13.0.0 | MIT-CMU, with bundled library notices |
| pycparser | 3.12 | BSD-3-Clause |
| pydyf | 0.13.0 | BSD-3-Clause |
| pypdf | 7.1.0 | BSD-3-Clause |
| pyphen | 0.18.1 | GPL-2.0-or-later OR LGPL-2.1-or-later OR MPL-1.1; dictionaries have individual notices |
| referencing | 0.37.0 | MIT |
| rpds-py | 2026.9.1 | MIT |
| tinycss2 | 1.5.1 | BSD-3-Clause |
| tinyhtml5 | 2.1.0 | MIT |
| tzdata | 2026.6 | Apache-2.0 package, public-domain timezone data |
| weasyprint | 70.0 | BSD-3-Clause |
| webencodings | 0.6.1 | BSD-3-Clause |
| zopfli | 0.4.3 | Apache-2.0 |

Pyphen's metadata classifier says LGPL version 2 or later; its bundled license text is LGPL 2.1. Preserve its complete GPL/LGPL/MPL texts and dictionary notices. The template does not enable automatic hyphenation.

| Verification-only distribution | Version | Declared license |
| --- | --- | --- |
| iniconfig | 2.3.1 | MIT |
| packaging | 26.3 | Apache-2.0 OR BSD-2-Clause |
| pluggy | 1.7.0 | MIT |
| Pygments | 2.21.0 | BSD-2-Clause |
| pytest | 9.2.0 | MIT |

The virtual environment also contains the Debian-provided pip 25.1.1 installer (MIT, with bundled dependency notices). It is not used during rendering.

## Native runtime

`native-packages.lock` and `manifest.json` contain the complete Debian package/version inventory, including the base operating system and transitive libraries. The build checks that exact inventory. Full Debian copyright files remain in `/usr/share/doc/<package>/copyright`; some are links to the corresponding source package. These include component, test-data and build-tool terms that differ from the principal library license.

| Principal component | Exact Debian package version | Principal library terms |
| --- | --- | --- |
| Python 3.13 | 3.13.5-2+deb13u5 | PSF-2.0 and bundled notices |
| Pango | 1.56.3-1 | LGPL-2.0-or-later / LGPL-2.1-or-later and component notices |
| HarfBuzz | 10.2.0-1+deb13u1 | MIT-style and component notices |
| Fontconfig | 2.15.0-2.3 | MIT-style |
| FreeType | 2.13.3+dfsg-1+deb13u1 | FreeType License and component notices |
| GLib | 2.84.4-3~deb13u5 | LGPL-2.1-or-later and component notices |
| libffi | 3.4.8-2 | MIT/Expat and component notices |
| FriBidi | 1.0.16-1 | LGPL-2.1-or-later |
| Graphite2 | 1.3.14-2+deb13u1 | LGPL-2.1-or-later OR MPL-1.1 OR GPL-2.0-or-later |

The base image also installs DejaVu fonts through Debian dependencies. The renderer's private fontconfig does not include those system font directories; only the five files below participate in rendering.

## Packaged fonts

All five unmodified fonts declare SIL Open Font License 1.1 and unrestricted embedding (`OS/2.fsType = 0`). Their own copyright notices are in `src/lawyerbano_renderer/assets/licenses/FONT-NOTICES.txt`. The full [upstream license](https://github.com/notofonts/noto-fonts/blob/main/LICENSE) is included as `OFL-1.1.txt` beside it.

The font files were copied from the locally installed Arch `noto-fonts 1:2026.03.01-1` package after its package integrity check reported zero altered files. The generic distribution license did not match the fonts' own OFL declarations, so the embedded notices and upstream OFL text are the recorded basis.

| File | Font version | SHA-256 |
| --- | --- | --- |
| NotoSans-Regular.ttf | 2.015 | `478c558ea716033cd60c03438f628dfa75694dcf6b5f6d505a2f05fd2b4f3823` |
| NotoSansDevanagari-Regular.ttf | 2.006 | `306b53ecfb182a504dd8a7446093c316387d2fd8dc350d0792ed1753fe0996cd` |
| NotoSansBengali-Regular.ttf | 3.011 | `b55c62ee531e3214da6c0701daecea89a52ba42db7d8206b92e6b51f397a3193` |
| NotoSansArabic-Regular.ttf | 2.013 | `bdff3e5659d67e67def05b33f749683b9376ae819d65d3dd62ac4640b3aaef48` |
| NotoSansHebrew-Regular.ttf | 3.001 | `cdefaf8efd47045f6820928eba84db5bed7557539328952b5f828315485e02ee` |

Upstream font projects: [Latin/Greek/Cyrillic](https://github.com/notofonts/latin-greek-cyrillic), [Devanagari](https://github.com/notofonts/devanagari), [Bengali](https://github.com/notofonts/bengali), [Arabic](https://github.com/notofonts/arabic), [Hebrew](https://github.com/notofonts/hebrew). The font bytes and template assets are checked against the machine-readable manifest before rendering.
