"""Install built agents into a server data dir: publish-local.py DIST_DIR DATA_DIR VERSION.
The running server notices the new current.json within ~10 s and pushes the update."""
import json, os, re, shutil, sys
dist, data, ver = sys.argv[1:4]
dst = os.path.join(data, 'releases', ver)
os.makedirs(dst, exist_ok=True)
files = {}
for line in open(os.path.join(dist, 'checksums.txt')):
    sha, name = line.split()
    name = name.lstrip('*')
    m = re.match(r'^slc-agent_([a-z]+)_([a-z0-9]+)(\.exe)?$', name)
    if not m: continue
    shutil.copy(os.path.join(dist, name), os.path.join(dst, name))
    files[m[1] + '_' + m[2]] = {'name': name, 'sha256': sha}
tmp = os.path.join(data, 'releases', 'current.json.tmp')
json.dump({'version': ver, 'files': files}, open(tmp, 'w'), indent=1)
os.replace(tmp, os.path.join(data, 'releases', 'current.json'))
print('published', ver, sorted(files))
