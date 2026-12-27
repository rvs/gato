import asyncio,websockets,json,time,urllib.request
IP="192.168.86.158"
def st(): return json.load(urllib.request.urlopen(f"http://{IP}/api/status",timeout=5))
async def main():
    t0=time.time()
    while True:
        s=st(); print(time.strftime('%T'),s,flush=True)
        if s['mode']!=1: print('not in brew mode, abort'); return
        if s['ct']>=89.5: break
        if time.time()-t0>600: print('timeout'); return
        await asyncio.sleep(5)
    async with websockets.connect(f'ws://{IP}/ws') as ws:
        await ws.send(json.dumps({'tp':'req:process:activate'})); a=time.time()
        while time.time()-a<5: await asyncio.wait_for(ws.recv(),6)
        await ws.send(json.dumps({'tp':'req:process:deactivate'})); await asyncio.sleep(1)
        await ws.send(json.dumps({'tp':'req:process:clear'})); await asyncio.sleep(1.5)
        while True:
            x=json.loads(await asyncio.wait_for(ws.recv(),6))
            if x.get('tp')=='evt:status' and 'ct' in x: print(time.strftime('%T'),'FLUSHED; pump',x.get('pw'),'ct',round(x['ct'],1),flush=True); return
asyncio.run(main())
