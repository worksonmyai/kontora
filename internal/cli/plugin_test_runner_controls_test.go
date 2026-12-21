package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const fixtureControlsPackage = `
return k.plugin{name='builds',api_version=2,required_features={'view_controls'},
  permissions={'state.read','state.write','tickets.read'},
  commands={{id='pick',scope='ticket',label='Pick',confirmation='Pick this build?',
    fields={{name='build',type='int',required=true,min=1,max=3},
      {name='channel',type='string',enum={'beta','stable'},required=true},
      {name='token',type='string',sensitive=true,default='PRIVATE_TOKEN'}},
    run=function(input)
      assert(input.inspection==nil and input.ticket_id=='abc')
      k.state.set('picked',input.args.build)
      return {}
    end}},
  views={{id='pending',kind='queue',label='Pending',features={'view_controls'},commands={'pick'},
    render=function(input)
      local function action(build)
        return {type='form',label='Pick',command='pick',ticket=input.tickets[1].id,row=2,
          preset={build=build},choices={channel={'beta'}},disabled_reason=k.state.get('picked') and 'Picked' or nil}
      end
      return {components={
        {type='table',columns={'Build'},rows={{'one'},{'two'}},actions={action(1),action(2)},
          searchable=true,sortable=true,page_size=1},
        {type='chart',columns={'Status','Count'},rows={{'Pending','2'}}}}}
    end}}}`

func TestPluginSequenceViewControls(t *testing.T) {
	const first = `{"type":"form","label":"Pick","command":"builds/pick","ticket":"abc","row":2,"preset":{"build":1},"choices":{"channel":["beta"]}}`
	second := strings.Replace(first, `"build":1`, `"build":2`, 1)
	view := `{"method":"view","input":{"tickets":[{"id":"abc"}]},"result":{"components":[
		{"type":"table","columns":["Build"],"rows":[["one"],["two"]],"actions":[` + first + `,` + second + `],
		 "searchable":true,"sortable":true,"page_size":1},
		{"type":"chart","columns":["Status","Count"],"rows":[["Pending","2"]]}]}}`
	command := `{"method":"command","input":{"request_id":"r","ticket_id":"abc","revision":"same","confirmed":true,
		"inspection":{"view":"builds/pending","control":` + second + `},"args":{"build":2,"channel":"beta"}}`
	const refused = `,"error":{"contains":"inspected view control"}`
	steps := []string{view}
	for _, invalid := range []string{
		strings.Replace(command, second, first, 1),
		strings.Replace(command, `"row":2`, `"row":1`, 1),
		strings.Replace(command, `"channel":"beta"`, `"channel":"stable"`, 1),
		strings.Replace(command, `"ticket_id":"abc"`, `"ticket_id":"other"`, 1),
		strings.Replace(command, `"control":`, `"tickets":["abc"],"control":`, 1),
	} {
		steps = append(steps, invalid+refused+`,"absent":["picked"]}`)
	}
	steps = append(steps, command+`,"state":{"picked":2}}`, strings.Replace(command, `"r"`, `"again"`, 1)+refused+`}`)
	const options = "preset={build=build},choices={channel={'beta'}},disabled_reason=k.state.get('picked') and 'Picked' or nil"
	for _, tc := range []struct{ name, changed string }{
		{"disabled", options},
		{"preset", "preset={build=k.state.get('picked') and 3 or build},choices={channel={'beta'}}"},
		{"choices", "preset={build=build},choices={channel=k.state.get('picked') and {'beta','stable'} or {'beta'}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := strings.Replace(fixtureControlsPackage, options, tc.changed, 1)
			out, err := runPackageFixture(t, script, `{"version":2,"grants":["state.read","state.write","tickets.read"],"steps":[`+strings.Join(steps, ",")+`]}`)
			require.NoError(t, err)
			require.Equal(t, "OK: builds (8 steps)\n", out)
		})
	}
}

func TestPluginSequenceQueueSelection(t *testing.T) {
	const script = `return k.plugin{name='builds',api_version=2,required_features={'view_controls'},
	  permissions={'state.read','state.write','tickets.read'},
	  commands={{id='pick',scope='ticket',label='Pick',run=function(i)
	    k.state.set('picked',i.ticket_id) return {}
	  end}},
	  views={{id='pending',kind='queue',label='Pending',features={'view_controls'},commands={'pick'},
	    render=function()
	      return {components={
	        {type='ticket_list',tickets=k.state.get('picked') and {'other'} or {'abc','other'}},
	        {type='button',command='pick'},
	        {type='button',command='pick',ticket='abc'},
	        {type='table',columns={'Job'},rows={{'one'}},actions={{type='button',row=1,command='pick',ticket='abc'}}}}}
	    end}}}`
	const control = `{"type":"button","command":"builds/pick"}`
	const fixed = `{"type":"button","command":"builds/pick","ticket":"abc"}`
	const row = `{"type":"button","command":"builds/pick","row":1,"ticket":"abc"}`
	const refused = `"error":{"contains":"inspected view control"}`
	command := func(id, target, action, result string) string {
		return `{"method":"command","input":{"request_id":"` + id + `","ticket_id":"` + target + `","revision":"same",
			"inspection":{"view":"builds/pending","control":` + action + `}},` + result + `}`
	}
	steps := []string{
		`{"method":"view","input":{"tickets":[{"id":"abc"},{"id":"other"}]},"result":{"components":[
			{"type":"ticket_list","tickets":["abc","other"]},` + control + `,` + fixed + `,
			{"type":"table","columns":["Job"],"rows":[["one"]],"actions":[` + row + `]}]}}`,
		command("wrong", "other", fixed, refused),
		command("pick", "abc", control, `"state":{"picked":"abc"}`),
		command("removed", "abc", control, refused),
		command("fixed-removed", "abc", fixed, refused),
		command("row", "abc", row, `"result":{}`),
	}
	_, err := runPackageFixture(t, script, `{"version":2,"grants":["state.read","state.write","tickets.read"],"steps":[`+strings.Join(steps, ",")+`]}`)
	require.NoError(t, err)
}

func TestPluginSequenceControlFields(t *testing.T) {
	for _, tc := range []struct{ name, old, next, want string }{
		{"board scope", "scope='ticket'", "scope='board'", "ticket commands"},
		{"sensitive preset", "preset={build=build}", "preset={token='secret'}", "public command field"},
		{"invalid preset", "preset={build=build}", "preset={build=4}", "preset.build"},
		{"invalid choice", "choices={channel={'beta'}}", "choices={channel={'other'}}", "choices.channel"},
		{"wrong field", "choices={channel={'beta'}}", "choices={missing={'beta'}}", "public string field"},
		{"outside snapshot", "ticket=input.tickets[1].id", "ticket='other'", "outside the view snapshot"},
		{"nested action", "row=2", "row=2,children={{type='text',text='nested'}}", "without children"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := strings.Replace(fixtureControlsPackage, tc.old, tc.next, 1)
			_, err := runPackageFixture(t, script, `{"version":2,"grants":["tickets.read","state.read"],"steps":[
				{"method":"view","input":{"tickets":[{"id":"abc"}]},"error":{"contains":"`+tc.want+`"}}]}`)
			require.NoError(t, err)
		})
	}
}

func TestPluginSequenceControlDetail(t *testing.T) {
	const script = `return k.plugin{name='detail',api_version=2,required_features={'view_controls'},permissions={'tickets.read'},
	  commands={{id='pick',label='Pick',scope='ticket',fields={{name='go',type='bool',default=true}},
	    run=function(i) assert(i.args.go and i.ticket_id=='abc' and i.revision=='v1') return {} end}},
	  views={{id='panel',kind='ticket_panel',label='Inspect',features={'view_controls'},commands={'pick'},
	    render=function() return {components={{type='button',command='pick',preset={go=true}}}} end}}}`
	const control = `{"type":"button","command":"detail/pick","ticket":"abc","preset":{"go":true}}`
	const inspection = `{"view":"detail/panel","tickets":["abc"],"control":` + control + `}`
	_, err := runPackageFixture(t, script, `{"version":2,"grants":["tickets.read"],"steps":[
	  {"method":"view","input":{"tickets":[{"id":"abc","revision":"v1"}]},"result":{"components":[`+control+`]}},
	  {"method":"command","input":{"request_id":"stale","ticket_id":"abc","revision":"v2","inspection":`+inspection+`},"error":{"contains":"inspected view control"}},
	  {"method":"command","input":{"request_id":"ok","ticket_id":"abc","revision":"v1","inspection":`+inspection+`},"result":{}}]}`)
	require.NoError(t, err)
}

func TestPluginSequenceStateStore(t *testing.T) {
	const script = `return k.plugin{name='store',api_version=2,state_version=2,required_features={'state_store'},
	 permissions={'state.read','state.write'},
	 commands={{id='load',label='Load',scope='board',run=function()
	   assert(not pcall(k.state.batch,{{op='set',key='partial',value=1},{op='set',key='bad',ttl=0,value=2}}))
	   k.state.batch{{op='set',key='ci/z',value=k.json.null},{op='set',key='ci/a',value=1,ttl=5},{op='delete',key='old'}}
	   local entries=k.state.scan('ci/')
	   assert(#entries==2 and entries[1].key=='ci/a' and entries[1].value==1 and entries[2].value==k.json.null)
	   return {}
	 end}},
	 views={{id='summary',kind='page',label='Summary',render=function()
	   assert(not pcall(k.state.batch,{{op='delete',key='ci/z'}}))
	   local entries=k.state.scan('ci/')
	   return {components={{type='text',text=entries[1].key}}}
	 end}}}`
	out, err := runPackageFixture(t, script, `{"version":2,"grants":["state.read","state.write"],"state":{"old":1,"a":true},"steps":[
	 {"method":"command","input":{"request_id":"r"},"absent":["old","partial","bad"],"state":{"ci/a":1,"ci/z":null}},
	 {"method":"view","advance":"4s","result":{"components":[{"type":"text","text":"ci/a"}]}},
	 {"method":"view","advance":"1s","result":{"components":[{"type":"text","text":"ci/z"}]},"absent":["ci/a"],"state":{"ci/z":null}}]}`)
	require.NoError(t, err)
	require.Equal(t, "OK: store (3 steps)\n", out)
}
