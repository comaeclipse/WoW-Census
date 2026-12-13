"""Read-only, random-access view of pg_basebackup's uncompressed WAL tar.

PostgreSQL writes only to an overlay above this mount during the isolated
drill. The original tar and its SHA256 remain immutable.
"""
import errno
import os
import posixpath
import pwd
import stat
import sys
import tarfile
from fusepy import FUSE, FuseOSError, Operations

class Archive(Operations):
    def __init__(self, path):
        self.fd = os.open(path, os.O_RDONLY)
        self.user = pwd.getpwnam('postgres')
        self.entries = {'/':None}
        with tarfile.open(path,'r:') as t:
            for m in t:
                name = '/' + m.name.removeprefix('./').rstrip('/')
                if '..' in name.split('/') or '//' in name or not (m.isreg() or m.isdir()):
                    raise ValueError('invalid WAL entry')
                if name in self.entries and m.isreg():
                    raise ValueError('duplicate WAL name')
                self.entries[name] = m
                parent = posixpath.dirname(name)
                while parent not in self.entries:
                    self.entries[parent] = None
                    parent = posixpath.dirname(parent)

    def getattr(self, path, fh=None):
        if path not in self.entries:
            raise FuseOSError(errno.ENOENT)
        m = self.entries[path]
        directory = not m or m.isdir()
        return dict(st_mode=(stat.S_IFDIR | 0o700) if directory else (stat.S_IFREG | 0o600),
                    st_size=0 if directory else m.size, st_uid=self.user.pw_uid,
                    st_gid=self.user.pw_gid, st_nlink=2 if directory else 1,
                    st_mtime=int(m.mtime) if m else 0)

    def readdir(self, path, fh):
        return ['.','..'] + [posixpath.basename(k) for k in self.entries
                             if k!='/' and posixpath.dirname(k)==path]

    def open(self, path, flags):
        if flags & os.O_ACCMODE != os.O_RDONLY:
            raise FuseOSError(errno.EROFS)
        return 0

    def read(self,path,size,offset,fh):
        m = self.entries[path]
        return os.pread(self.fd,max(0,min(size,m.size-offset)),m.offset_data+offset)

if __name__=='__main__':
    FUSE(Archive(sys.argv[1]),sys.argv[2],ro=True,allow_other=True,
         default_permissions=True,nothreads=True,foreground=True)
