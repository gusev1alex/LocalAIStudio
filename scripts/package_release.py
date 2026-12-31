"""Package already compiled Studio artifacts. Signing is a separate offline step."""
from pathlib import Path
import datetime,hashlib,json,sys,zipfile,stat
source,out=map(Path,sys.argv[1:3])
key=Path("backend/updater.go").read_text().split('PinnedReleasePubKeyHex = "')[1].split('"')[0]
assert len(key)==64
version="0.6.0"
repo="gusev1alex/LocalAIStudio"
assets={}
out.mkdir(exist_ok=False)
for target,folder in [('darwin-arm64',source/'Local AI Studio.app'),('windows-amd64',source/'windows-amd64/LocalAIStudio')]:
    archive=out/f"LocalAIStudio-{target}.zip"
    backend=folder/('Contents/Resources/localai-backend' if target=='darwin-arm64' else 'Resources/localai-backend.exe')
    assert key.encode() in backend.read_bytes()
    expected={"Resources/"+n for n in ("studio-version.txt","voice.py","worker.py","runtime.py","THIRD_PARTY_NOTICES.md")}
    if target=="darwin-arm64":
        expected={"Contents/"+n for n in expected|{"Info.plist","MacOS/LocalAIStudio","Resources/WindowAX","Resources/LocalAIStudio.icns","Resources/MetalFXUpscale","Resources/localai-backend","_CodeSignature/CodeResources"}}
    else:expected|={"LocalAIStudio.exe","Resources/localai-backend.exe"}
    actual={p.relative_to(folder).as_posix() for p in folder.rglob("*") if p.is_file()}
    assert actual==expected,actual^expected
    with zipfile.ZipFile(archive,"x",compression=zipfile.ZIP_DEFLATED,compresslevel=9) as z:
        for name in sorted(expected):
            p=folder/name
            assert not p.is_symlink() and p.resolve().is_relative_to(folder.resolve())
            data=p.read_bytes()
            assert not any(t in data for t in (b'/Users/',b'/private/var/folders/',b'\\Users\\',b'BEGIN OPENSSH PRIVATE KEY-----')),name
            zi=zipfile.ZipInfo(folder.name+'/'+name,(2026,12,30,0,0,0))
            zi.create_system=3
            zi.external_attr=(stat.S_IFREG|(0o755 if p.stat().st_mode & 0o111 else 0o644))<<16
            z.writestr(zi,data,compress_type=zipfile.ZIP_DEFLATED)
    assets[target]=dict(name=archive.name,url=f"https://github.com/{repo}/releases/download/v{version}/{archive.name}",size=archive.stat().st_size,sha256=hashlib.sha256(archive.read_bytes()).hexdigest())
manifest=dict(version=version,repo=repo,assets=assets,published_at=datetime.datetime.now(datetime.timezone.utc).isoformat(),notes="Local AI Studio 0.6.0 · public web research, source memory, bounded agent generation, pinned offline SQLite dependencies")
(out/'release-manifest.json').write_text(json.dumps(manifest,ensure_ascii=False,indent=2)+"\n")
(out/'release-public-key.hex').write_text(key+"\n")
(out/'SHA256SUMS').write_text("".join(a["sha256"]+"  "+a["name"]+"\n" for a in assets.values()))

