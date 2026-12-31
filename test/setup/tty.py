#!/usr/bin/env python3
"""tty.py <columns> <seconds> <second:key,…> <command …>: a command in a terminal of its own, with keys pressed at certain times.
After the time Ctrl+C is pressed. The last line is its exit status."""
import pty,os,sys,time,select,fcntl,termios,struct
# tty.py <cols> <seconds> <keys: "sek:taste,…"> cmd…
cols,secs,keys=int(sys.argv[1]),float(sys.argv[2]),[k.split(':',1) for k in sys.argv[3].split(',') if k]
pid,fd=pty.fork()
if pid==0: os.execvp(sys.argv[4],sys.argv[4:])
fcntl.ioctl(fd,termios.TIOCSWINSZ,struct.pack('HHHH',45,cols,0,0))
t=time.time(); out=b''
while time.time()-t<secs:
    while keys and time.time()-t>float(keys[0][0]):
        os.write(fd,keys.pop(0)[1].encode().decode('unicode_escape').encode('latin1'))
    r,_,_=select.select([fd],[],[],.2)
    if r:
        try: d=os.read(fd,65536)
        except OSError: break
        if not d: break
        out+=d
else:
    os.write(fd,b'\x03'); time.sleep(2)
    try: out+=os.read(fd,65536)
    except OSError: pass
sys.stdout.buffer.write(out)
try: print('\n[exit]',os.waitstatus_to_exitcode(os.waitpid(pid,0)[1]))
except Exception as e: print(e)
