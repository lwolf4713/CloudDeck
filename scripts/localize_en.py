"""Build independent English UI resources from the maintained locale catalog.
Only source literals are translated. Runtime filenames, paths, account names,
metadata and user-entered text are not modified. Fail closed on unmapped text.
Run from repository root: python3 scripts/localize_en.py
"""
import pathlib,re,sys
web=pathlib.Path("web")
catalog=dict(line.split("\t",1) for line in pathlib.Path("locales/en.tsv").read_text(encoding="utf-8").splitlines() if line.strip() and not line.startswith("#"))
cjk=re.compile(r"[\u3400-\u9fff]+")
files=["index.html","app.js","v11.js","v17.js","v18.js","v19.js","v20.js","platform.html","platform.js"]
missing=set()
for f in files:
    src=(web/f).read_text(encoding="utf-8")
    missing.update(set(cjk.findall(src))-catalog.keys())
if missing:
    print("Missing translations:", sorted(missing),file=sys.stderr);sys.exit(1)
for f in files:
    src=(web/f).read_text(encoding="utf-8")
    def translate(m):
        label=catalog[m.group()]
        # Chinese does not require word spacing next to Western text.
        prev=src[m.start()-1:m.start()]
        nxt=src[m.end():m.end()+1]
        if prev and prev.isascii() and prev.isalnum():label=" "+label
        if nxt and nxt.isascii() and nxt.isalnum():label+=" "
        return label
    en=cjk.sub(translate,src)
    # Retain code and dynamic expressions unchanged. Normalize full-width
    # punctuation used solely within interface strings and comments.
    en=en.translate(str.maketrans({"，":", ","。":". ","：":": ","；":"; ","？":"?","！":"!","（":" (","）":")","、":", ","「":"“","」":"”"}))
    en=en.replace("Manage uploads, Download, cross-drive transfers and recovery","Manage uploads, downloads, cross-drive transfers and recovery").replace("Page ${out.page} page /","Page ${out.page} /").replace("CloudDeck CloudDeck","CloudDeck").replace("•  CloudDeck","• CloudDeck")
    en=en.replace('lang="zh-CN"','lang="en"')
    if f=="index.html":
        for name in ["app.js","v11.js","v17.js","v18.js","v19.js","v20.js"]:
            en=en.replace('src="/'+name+'"','src="/en-'+name+'"')
    if f=="platform.html":
        en=en.replace('src="/platform.js"','src="/en-platform.js"')
    dest=web/("en-"+f)
    dest.write_text(en,encoding="utf-8")
    print(dest)
