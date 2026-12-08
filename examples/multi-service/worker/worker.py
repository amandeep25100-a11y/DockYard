import os, time
print("worker started, api=%s" % os.environ.get("API_URL", "http://api:8000"), flush=True)
n = 0
while True:
    n += 1
    print("worker tick %d" % n, flush=True)
    time.sleep(2)
