# mergerfs: a held-open pool handle keeps new pool opens on the old bytes after a member-disk exchange

Measured 2026-12-18 for the expert council (`docs/decisions/2026-12-18-replace-via-member-disk.md`, condition 6).
Privileged Debian 13 container, mergerfs v2.42.0 (official trixie arm64 package), two loop XFS members,
`cache.files=off,category.create=epmfs,minfreespace=0`. Container setup as in `exp.sh` below; probe `exp.py`.

Result: while the original stays open through the pool, every new pool open reads the original's bytes (≥3 s,
past the 1 s attribute cache) although the pool path's `user.dpd.token` and inode number already show the copy.
Once the last pool handle of the original closes, a new pool open reads the copy. Not measured: how long media
servers and torrent clients hold a file open while idle.

```
A 2414d346ea21 B d6b193972cc3
before exchange, new FD: allpaths=/mnt/d1/films/a.mkv token=none(No data available) fd-read=OLD(A)
member exchange: ok
t+0s .. t+3.0s, FD1 open, new FD2 each time: token=copy-token fd-read=OLD(A)
FD1 itself (opened before exchange): token=copy-token fd-read=OLD(A)
after FD1 closed, new FD: token=copy-token fd-read=NEW(B)
after FD1 closed +2s, new FD: token=copy-token fd-read=NEW(B)
```

`exp.sh`:
```sh
set -e
apt-get update -qq >/dev/null && apt-get install -y -qq xfsprogs python3 fuse3 attr >/dev/null 2>&1
dpkg -i /exp/mergerfs_2.42.0.debian-trixie_arm64.deb >/dev/null 2>&1 || apt-get install -f -y -qq >/dev/null 2>&1
mergerfs --version | head -1
for d in 1 2; do truncate -s 300M /tmp/d$d.img; mkfs.xfs -q /tmp/d$d.img; mkdir -p /mnt/d$d; mount -o loop /tmp/d$d.img /mnt/d$d; done
mkdir -p /mnt/pool /mnt/d1/films
mergerfs -o cache.files=off,category.create=epmfs,minfreespace=0 /mnt/d1:/mnt/d2 /mnt/pool
python3 /exp/exp.py
```

`exp.py`:
```python
import ctypes, os, hashlib, time
l = ctypes.CDLL("libc.so.6", use_errno=True)
P="/mnt/pool/films/a.mkv"; M="/mnt/d1/films/a.mkv"; Mp="/mnt/d1/films/.a.mkv.partial"
A=os.urandom(8<<20); B=os.urandom(8<<20)
open(P,"wb").write(A)                      # original written through the pool
open(Mp,"wb").write(B)                     # copy written on the member disk
os.setxattr(Mp,"user.dpd.token",b"copy-token")
ha,hb=hashlib.sha256(A).hexdigest()[:12],hashlib.sha256(B).hexdigest()[:12]
print("A",ha,"B",hb)
def who(h): return "NEW(B)" if h==hb else "OLD(A)" if h==ha else "??"
def tok(p):
    try: return os.getxattr(p,"user.dpd.token").decode()
    except OSError as e: return "none("+os.strerror(e.errno)+")"
def look(label, fd=None):
    own = fd is None
    if own: fd=os.open(P,os.O_RDONLY)
    os.lseek(fd,0,0); data=b""
    while True:
        c=os.read(fd,1<<20)
        if not c: break
        data+=c
    h=hashlib.sha256(data).hexdigest()[:12]
    st=os.fstat(fd)
    print(f"{label}: allpaths={os.getxattr(P,'user.mergerfs.allpaths').decode()} token={tok(P)} fd-read={who(h)} fstat-size={st.st_size} ino={st.st_ino}")
    if own: os.close(fd)
fd1=os.open(P,os.O_RDONLY); os.read(fd1,4096)       # FD1: original held open through the pool
look("before exchange, new FD")
r=l.renameat2(-100,M.encode(),-100,Mp.encode(),2)
print("member exchange:", "ok" if r==0 else os.strerror(ctypes.get_errno()))
for t in (0,0.2,0.5,1.0,1.5,3.0):
    time.sleep(t if t==0 else t-(prev if 'prev' in dir() else 0)); prev=t
    fd2=os.open(P,os.O_RDONLY)
    look(f"t+{t}s FD1 open, new FD2", fd2); os.close(fd2)
look("FD1 itself (opened before exchange)", fd1)
os.close(fd1)
look("after FD1 closed, new FD")
time.sleep(2)
look("after FD1 closed +2s, new FD")
```
