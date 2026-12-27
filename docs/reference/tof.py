import asyncio,websockets,json,statistics
async def m():
  v=[]
  async with websockets.connect('ws://192.168.86.158/ws') as ws:
    while len(v)<20:
      x=json.loads(await asyncio.wait_for(ws.recv(),6))
      if x.get('tp')=='evt:status' and 'tof' in x: v.append(x['tof'])
  print(v,'median',statistics.median(v))
asyncio.run(m())
