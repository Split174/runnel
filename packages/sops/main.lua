return {get=function(ctx,c,key)
  if key ~= '' and key:sub(1,1) ~= '/' then ctx.fail('invalid','SOPS key must be a JSON Pointer, e.g. /api/token') end
  local kind = c.file:lower():match('%.json$') and 'json' or 'yaml'
  local r = ctx.exec({'sops','--decrypt','--input-type',kind,'--output-type','yaml','--',c.file},{timeout=c.timeout})
  if r.exit_code ~= 0 then ctx.fail('unavailable','SOPS could not decrypt the file; verify the file and SOPS age key configuration') end
  local v = ctx.yaml.document(r.stdout):get(key)
  if v == nil then ctx.fail('not_found','SOPS field not found') end
  if type(v) ~= 'string' then ctx.fail('invalid','SOPS field is not a string') end
  return v
end}
