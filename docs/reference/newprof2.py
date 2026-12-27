import asyncio,websockets,json
from prof import req
def ph(name,phase,dur,press,trans=("instant",0),targets=()):
    return {"name":name,"phase":phase,"valve":1,"duration":dur,"temperature":92,
            "transition":{"type":trans[0],"target":"time","duration":trans[1],"adaptive":trans[0]=="linear"},
            "pump":{"target":"pressure","pressure":press,"flow":0},"targets":list(targets)}
prof={"id":"VniIfxmQUT","label":"Merry & Bright Bloom","type":"pro",
 "description":"Medium fruity (Bird & Bear Merry and Bright) - Niche ~16 - 18g in, 40-45g out - stop by scale | 3 bar fill & soak, 9 bar peak, decline to 6 bar. 92C for sweetness & fruit.",
 "temperature":92,"dose":18,"favorite":True,"utility":False,
 "phases":[
  ph("Fill","preinfusion",12,3,targets=[{"type":"pressure","operator":"gte","value":2.8}]),
  ph("Soak","preinfusion",8,3),
  ph("Ramp","brew",4,9,trans=("linear",4),targets=[{"type":"pressure","operator":"gte","value":8.8}]),
  ph("Peak","brew",8,9),
  ph("Decline","brew",20,6,trans=("linear",20)),
 ]}
async def main():
    async with websockets.connect('ws://192.168.86.158/ws') as ws:
        s=await req(ws,{'tp':'req:profiles:save','profile':prof}); pid=s['profile']['id']; print('saved',pid)
        await req(ws,{'tp':'req:profiles:select','id':pid}); print('selected')
asyncio.run(main())
