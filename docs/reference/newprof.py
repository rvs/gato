import asyncio,websockets,json
from prof import req
V={"type":"volumetric","operator":"gte","value":40}
P={"type":"pumped","operator":"gte","value":100}
def ph(name,phase,dur,press,trans=("instant",0),targets=(),flow=0):
    return {"name":name,"phase":phase,"valve":1,"duration":dur,"temperature":88,
            "transition":{"type":trans[0],"target":"time","duration":trans[1],"adaptive":trans[0]=="linear"},
            "pump":{"target":"pressure","pressure":press,"flow":flow},"targets":[P,*targets,V]}
prof={"label":"Colombia Dark Bloom","type":"pro",
 "description":"Dark roast - Medium-coarse (Niche ~19-20) - 18g in, 40g out - 30-40s | Gentle 2.5 bar fill & soak, 7 bar peak, declining to 5 bar. Low temp & pressure for smooth, low-bitterness dark roasts.",
 "temperature":88,"dose":18,"favorite":True,"utility":False,
 "phases":[
  ph("Fill","preinfusion",12,2.5,targets=[{"type":"pressure","operator":"gte","value":2.2}]),
  ph("Soak","preinfusion",6,2.5),
  ph("Ramp","brew",4,7,trans=("linear",4),targets=[{"type":"pressure","operator":"gte","value":6.8}]),
  ph("Peak","brew",6,7),
  ph("Decline","brew",30,5,trans=("linear",30)),
 ]}
async def main():
    async with websockets.connect('ws://192.168.86.158/ws') as ws:
        s=await req(ws,{'tp':'req:profiles:save','profile':prof}); pid=s['profile']['id']; print('saved',pid,s['profile']['label'])
        await req(ws,{'tp':'req:profiles:select','id':pid}); print('selected')
        r=await req(ws,{'tp':'req:profiles:list'})
        print([(p['label'],p['temperature'],p['selected']) for p in r['profiles']])
asyncio.run(main())
