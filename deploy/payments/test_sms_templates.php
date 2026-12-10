<?php
require __DIR__.'/SmsTemplates.php';
use MightyFin\Ussd\SmsTemplates;
$checks=0;function check($ok,$label){global $checks;if(!$ok)throw new RuntimeException('FAILED: '.$label);$checks++;}
function rejects($fn,$label){try{$fn();}catch(InvalidArgumentException $e){check(true,$label);return;}check(false,$label);}
$c=SmsTemplates::catalogue();$keys=[];$counts=['live'=>0,'prepared'=>0,'blocked'=>0];
foreach($c['templates'] as $t) {
 check(!isset($keys[$t['key']]),'unique key');$keys[$t['key']]=true;$counts[$t['activation']]++;
 check(!empty($t['event'])&&!empty($t['recipient'])&&!empty($t['required_evidence']),'event and recipient assessment');
 if($t['activation']==='blocked'){rejects(fn()=>SmsTemplates::render($t['key'],[]),'pending/unknown blocked');continue;}
 preg_match_all('/\{([a-z_]+)\}/',$t['body'],$m);$fields=[];
 foreach(array_unique($m[1]) as $field)$fields[$field]=$c['field_definitions'][$field]['example'];
 $text=SmsTemplates::render($t['key'],$fields);check(str_starts_with($text,'MightyFin: ')&&strlen($text)<=160,'rendered brand and size');
 check(str_contains($text,$fields['notification_at'].' CAT.'),'every sendable template has date time and timezone');
 if($t['activation']==='prepared')rejects(fn()=>SmsTemplates::render($t['key'],$fields,true),'prepared events cannot send');
 // Boundary values must also fit; use a maximum-length official HTTPS URL.
 foreach($fields as $field=>$value) {
  $fields[$field]=match($c['field_definitions'][$field]['type']) {'money'=>'9999999999999.99','reference'=>str_repeat('R',24),'date'=>'2099-12-31','datetime'=>'31/12/2099 23:59','otp'=>'999999','https_url'=>'https://mightyfinance.co.zm/'.str_repeat('x',65-strlen('https://mightyfinance.co.zm/'))};
 }
 $text=SmsTemplates::render($t['key'],$fields);check(strlen($text)<=160,'boundary field sizes fit');
}
check($counts===['live'=>2,'prepared'=>41,'blocked'=>4],'expected activation boundaries');
foreach(['0.00','-1.00','1e3','1.001',"20.00\nInjected"] as $a)rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>$a,'reference'=>'USSD-fixture','notification_at'=>'10/12/2026 11:30'],true),'money validated');
rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>'20.00','reference'=>'USSD-fixture','notification_at'=>'10/12/2026 11:30','password'=>'secret'],true),'extra fields blocked');
rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>'20.00','notification_at'=>'10/12/2026 11:30'],true),'missing reference blocked');
rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>'20.00','reference'=>'bad reference','notification_at'=>'10/12/2026 11:30'],true),'reference injection blocked');
rejects(fn()=>SmsTemplates::render('kyc.upload_link',['reference'=>'APP-123','notification_at'=>'10/12/2026 11:30','link'=>'https://evil.example/secret']),'foreign link blocked');
rejects(fn()=>SmsTemplates::render('kyc.upload_link',['reference'=>'APP-123','notification_at'=>'10/12/2026 11:30','link'=>'http://mightyfinance.co.zm/']),'HTTP link blocked');
rejects(fn()=>SmsTemplates::render('offer.expiring',['reference'=>'APP-123','notification_at'=>'10/12/2026 11:30','date'=>'2026-02-31']),'invalid calendar date blocked');
rejects(fn()=>SmsTemplates::render('security.otp',['code'=>'1234567','notification_at'=>'10/12/2026 11:30']),'invalid OTP blocked');
rejects(fn()=>SmsTemplates::render('missing',[]),'unknown key blocked');
rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>'20.00','reference'=>'USSD-fixture','notification_at'=>'31/02/2026 11:30'],true),'invalid notification date blocked');
rejects(fn()=>SmsTemplates::render('payment.paid',['amount'=>'20.00','reference'=>'USSD-fixture','notification_at'=>'10/12/2026 24:00'],true),'invalid notification time blocked');
echo json_encode(['passed'=>$checks,'templates'=>count($keys),'activation'=>$counts,'real_sms_sent'=>false]);
