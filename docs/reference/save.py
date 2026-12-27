import asyncio,websockets,json,uuid
from prof import req
async def main():
    r=json.load(open('/tmp/profiles.json'));p=[p for p in r['profiles'] if p['id']=='9bar'][0]
    p['temperature']=90; p['dose']=18
    async with websockets.connect('ws://192.168.86.158/ws') as ws:
        s=await req(ws,{'tp':'req:profiles:save','profile':p}); print('save',json.dumps(s)[:300])
        s=await req(ws,{'tp':'req:profiles:select','id':'9bar'}); print('select',json.dumps(s)[:200])
asyncio.run(main())
