const test=require('node:test');
const assert=require('node:assert/strict');
const view=require('../web/network-view.js');
const devices=[
 {name:'Apple TV',mac:'02:00:00:00:01:01',ips:['192.168.88.74'],known_ips:['192.168.88.73'],node_id:'mesh',node_name:'子节点',state:'online',connection:'wifi'},
 {name:'NAS',mac:'02:00:00:00:01:02',ips:['192.168.88.165'],node_id:'local',node_name:'主路由',state:'online',connection:'ethernet'},
 {name:'phone',mac:'02:00:00:00:01:03',ips:['192.168.88.182'],node_id:'mesh',state:'offline',connection:'wifi'},
 {name:'unknown',mac:'02:00:00:00:01:04',ips:[],state:'unknown'},
];
test('device locator combines IP aliases, compact MAC, node and state without changing records',()=>{
 const original=JSON.stringify(devices);
 assert.equal(view.filterDevices(devices,'192.168.88.73','','all')[0].name,'Apple TV');
 assert.equal(view.filterDevices(devices,'020000000101','mesh','online').length,1);
 assert.equal(view.filterDevices(devices,'192.168.88.182','','online').length,0);
 assert.equal(view.filterDevices(devices,'192.168.88.182','','all').length,1);
 assert.equal(view.filterDevices(devices,'','unknown','all').length,1);
 assert.equal(JSON.stringify(devices),original);
});
test('topology follows parent links, guards cycles and leaves unknown parents explicit',()=>{
 const nodes=[{id:'local',name:'主路由'},{id:'mesh',name:'子节点',parent_id:'local'},{id:'child',name:'末级',parent_id:'mesh'}];
 assert.equal(view.nodePath('child',nodes),'主路由 → 子节点 → 末级');
 assert.equal(view.nodePath('a',[{id:'a',name:'A',parent_id:'b'}]),'上级待确认 → A');
 assert.equal(view.nodePath('a',[{id:'a',name:'A',parent_id:'a'}]),'上级待确认 → A');
});
test('stale state and missing radio telemetry cannot become confirmed live metrics',()=>{
 assert.equal(view.stateLabel('online',false),'旧快照');
 assert.match(view.stateLabel('offline',true),/历史/);
 assert.match(view.connectionLabel({...devices[0],speed_mbps:2500}),/频段未上报/);
 assert.match(view.physicalRate({...devices[0],speed_mbps:2500}),/未上报/);
 assert.doesNotMatch(view.physicalRate({...devices[0],speed_mbps:2500}),/2500/);
 assert.equal(view.physicalRate(devices[1]),'');
});
