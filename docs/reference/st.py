import asyncio,websockets,json
async def main():
    async with websockets.connect("ws://192.168.86.158/ws") as ws:
        for _ in range(10):
            m=json.loads(await asyncio.wait_for(ws.recv(),6))
            if m.get('tp')=='evt:status' and 'ct' in m:
                print({k:v for k,v in m.items() if k not in('warn',)}); print([w for w in m.get('warn',[]) if w['a']]); return
asyncio.run(main())
