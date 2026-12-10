<?php
namespace MightyFin\Ussd;

// A versioned, fixed-copy catalogue. Rendering a template does not enable its
// event, choose a recipient or authorize sending. Only explicit live keys send.
final class SmsTemplates {
    public static function catalogue(): array {
        return json_decode(file_get_contents(__DIR__.'/templates/mightyfin-sms.json'),true,512,JSON_THROW_ON_ERROR);
    }
    public static function definition(string $key): array {
        foreach(self::catalogue()['templates'] as $template)if($template['key']===$key)return $template;
        throw new \InvalidArgumentException('Unknown SMS template.');
    }
    public static function render(string $key,array $fields,bool $forSending=false): string {
        $catalogue=self::catalogue();$template=self::definition($key);
        if($template['activation']==='blocked'||!is_string($template['body']))throw new \InvalidArgumentException('SMS outcome is blocked.');
        if($forSending && $template['activation']!=='live')throw new \InvalidArgumentException('SMS event is not connected.');
        preg_match_all('/\{([a-z_]+)\}/',$template['body'],$found);
        $required=array_values(array_unique($found[1]));$given=array_keys($fields);sort($required);sort($given);
        if($required!==$given)throw new \InvalidArgumentException('SMS fields do not match the template.');
        $replace=[];
        foreach($fields as $field=>$value) {
            $spec=$catalogue['field_definitions'][$field]??null;
            if(!$spec||!is_string($value)||strlen($value)>$spec['max_length']||!preg_match('/^[\x20-\x7e]+$/D',$value))throw new \InvalidArgumentException('Invalid SMS field.');
            switch($spec['type']) {
                case 'money':$ok=(bool)preg_match('/^(?:[1-9][0-9]{0,12}\.\d{2}|0\.(?:0[1-9]|[1-9][0-9]))$/D',$value);break;
                case 'reference':$ok=(bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9_-]*$/D',$value);break;
                case 'date':$date=\DateTimeImmutable::createFromFormat('!Y-m-d',$value);$ok=$date&&$date->format('Y-m-d')===$value;break;
                case 'datetime':$date=\DateTimeImmutable::createFromFormat('!d/m/Y H:i',$value,new \DateTimeZone('Africa/Lusaka'));$ok=$date&&$date->format('d/m/Y H:i')===$value;break;
                case 'otp':$ok=(bool)preg_match('/^[0-9]{6}$/D',$value);break;
                case 'https_url':
                    $url=parse_url($value);$host=strtolower($url['host']??'');
                    $ok=filter_var($value,FILTER_VALIDATE_URL)&&($url['scheme']??'')==='https'&&!isset($url['user'])&&!isset($url['pass'])
                        &&($host==='mightyfinance.co.zm'||str_ends_with($host,'.mightyfinance.co.zm'));break;
                default:$ok=false;
            }
            if(!$ok)throw new \InvalidArgumentException('Invalid SMS field.');
            $replace['{'.$field.'}']=$value;
        }
        $text=strtr($template['body'],$replace);
        if(str_contains($text,'{')||str_contains($text,'}')||!str_starts_with($text,'MightyFin: '))throw new \InvalidArgumentException('Invalid SMS text.');
        // All catalogue copy is ASCII GSM-7. Extension characters cost two units.
        if(str_contains($text,chr(96))||!preg_match('/^[\x20-\x7e]+$/D',$text))throw new \InvalidArgumentException('Unsupported SMS encoding.');
        $units=strlen($text)+preg_match_all('/[\^{}\\\\\[\]~|]/',$text);
        if($units>160)throw new \InvalidArgumentException('SMS exceeds a single message.');
        return $text;
    }
}
