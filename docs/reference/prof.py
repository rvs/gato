import asyncio,websockets,json,sys,uuid
async def req(ws,msg):
    rid=str(uuid.uuid4()); msg['rid']=rid; await ws.send(json.dumps(msg))
    while True:
        x=json.loads(await asyncio.wait_for(ws.recv(),15))
        if x.get('rid')==rid: return x
async def main():
    async with websockets.connect('ws://192.168.86.158/ws') as ws:
        r=await req(ws,{'tp':'req:profiles:list'})
        json.dump(r,open('/tmp/profiles.json','w'))
        for p in r.get('profiles',[]): print(p.get('id'),p.get('label'),p.get('temperature'),p.get('selected'),p.get('type'))
if __name__=="__main__": asyncio.run(main())
