local function action(ctx, i, restart)
  local function label(s) return #s <= 63 and (s:match('^[a-z0-9]$') or s:match('^[a-z0-9][a-z0-9%-]*[a-z0-9]$')) end
  local function name(s)
    if #s == 0 or #s > 253 or s:find('..',1,true) or s:sub(1,1)=='.' or s:sub(-1)=='.' then return false end
    for p in s:gmatch('[^.]+') do if not label(p) then return false end end
    return true
  end
  if not label(i.namespace) or not name(i.name) then ctx.fail('invalid','Expected Kubernetes DNS namespace and deployment names') end
  local a = {'kubectl', '--namespace='..i.namespace}
  if i.context then table.insert(a, '--context='..i.context) end
  if restart then table.insert(a,'rollout');table.insert(a,'restart') else table.insert(a,'get') end
  table.insert(a,'deployment/'..i.name)
  if not restart then table.insert(a,'-o');table.insert(a,'json') end
  local r = ctx.exec(a,{timeout=i.timeout})
  if r.exit_code ~= 0 then error('kubectl failed (exit '..r.exit_code..'); verify kubeconfig, context, RBAC and deployment',0) end
  if restart then return {outputs={restarted=true},summary='Rollout restart requested'} end
  return {outputs={deployment=ctx.json.decode(r.stdout)},summary='Deployment read'}
end
return {actions={deployment_get=function(ctx,i) return action(ctx,i,false) end, deployment_restart=function(ctx,i) return action(ctx,i,true) end}}
